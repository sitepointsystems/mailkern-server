<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\InternalApi;
use Mailkern\Tests\Fakes\FakeMailImportSource;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The import engine's progress reports (M8.5 slice I2, #896): POST /internal/v1/mailbox-imports/{id}/progress. A queued
 * or running import takes the counts and the state (running, paused for quota_full, finished, failed); a paused one
 * the counts only; an ended one nothing. Finishing and failing drop the refresh token at once. The answer's go_on is
 * true only while the import runs.
 */
final class MailboxImportProgressTest extends AppTestCase
{
    private const string SERVICE_TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string MAILBOX_PASSWORD = 'mailkern-first-password';
    private const string REFRESH = 'refresh-0.AAAA-example-token-value-never-shown';

    private FakeMailImportSource $source;
    private OpenApi $spec;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::SERVICE_TOKEN]), $this->clock);
        $this->source = new FakeMailImportSource($this->clock);
        $this->services->useMailImportSources(FakeMailImportSource::sources($this->source));
        $this->spec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
    }

    public function testTheEngineReportsAnImportsProgress(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox, 'import' => $id] = $this->queuedImport();
        $actor = $this->operatorActor();
        $service = $this->services->mailboxImportService();

        $r = $this->progress($id, ['state' => 'running', 'folders_total' => 10, 'folders_done' => 2, 'messages' => 40, 'bytes' => 120000, 'errors' => 1, 'last_error' => 'the source could not give a message']);
        self::assertSame(200, $r->status, $r->body);
        $this->assertAnswer($r, ['state' => 'running', 'state_reason' => null, 'go_on' => true]);
        $import = $service->get($actor, $tenant, $mailbox, $id)->toApi();
        self::assertSame(['folders_total' => 10, 'folders_done' => 2, 'messages' => 40, 'archive_messages' => 0, 'bytes' => 120000, 'errors' => 1, 'contacts' => null, 'calendar' => null, 'notes' => null], $import['progress']);
        self::assertSame(['running', 'the source could not give a message', true], [$import['state'], $import['last_error'], $import['token_held']]);

        // a person pauses it while the engine is at work: the counts still come in, and the engine is told to stop
        $service->pause($actor, $tenant, $mailbox, $id);
        $this->assertAnswer($this->progress($id, ['state' => 'running', 'folders_total' => 10, 'folders_done' => 3, 'messages' => 55, 'bytes' => 150000, 'errors' => 1]), ['state' => 'paused', 'state_reason' => 'by_person', 'go_on' => false]);
        $import = $service->get($actor, $tenant, $mailbox, $id);
        self::assertSame(['paused', 55, null], [$import->state, $import->messagesImported, $import->lastError]);
        // ... and an engine that says it paused for the quota does not turn a person's pause into its own
        $this->assertAnswer($this->progress($id, ['state' => 'paused', 'reason' => 'quota_full', 'folders_total' => 10, 'folders_done' => 3, 'messages' => 55, 'bytes' => 150000, 'errors' => 1]), ['state' => 'paused', 'state_reason' => 'by_person', 'go_on' => false]);

        // the mailbox is full: the engine pauses it, and a resume queues it again
        $service->resume($actor, $tenant, $mailbox, $id);
        $this->assertAnswer($this->progress($id, ['state' => 'paused', 'reason' => 'quota_full', 'folders_total' => 10, 'folders_done' => 4, 'messages' => 60, 'bytes' => 160000, 'errors' => 1]), ['state' => 'paused', 'state_reason' => 'quota_full', 'go_on' => false]);
        $service->resume($actor, $tenant, $mailbox, $id);
        // the engine pauses for the quota only, and fails with a reason
        self::assertSame(422, $this->progress($id, ['state' => 'paused', 'reason' => 'tired', 'folders_total' => 0, 'folders_done' => 0, 'messages' => 0, 'bytes' => 0, 'errors' => 0])->status);
        self::assertSame(422, $this->progress($id, ['state' => 'failed', 'folders_total' => 0, 'folders_done' => 0, 'messages' => 0, 'bytes' => 0, 'errors' => 0])->status);
        self::assertSame('queued', $service->get($actor, $tenant, $mailbox, $id)->state);

        // finished: it ends, the refresh token gone at once
        $done = $this->progress($id, ['state' => 'finished', 'folders_total' => 10, 'folders_done' => 10, 'messages' => 120, 'bytes' => 400000, 'errors' => 1]);
        $this->assertAnswer($done, ['state' => 'finished', 'state_reason' => null, 'go_on' => false]);
        $row = $this->db->row('SELECT refresh_token_sealed, token_sealed_at, ended_at, messages_imported FROM mailbox_imports WHERE public_id = ?', [$id]);
        self::assertSame([null, null, 120], [$row['refresh_token_sealed'], $row['token_sealed_at'], (int) $row['messages_imported']]);
        self::assertNotNull($row['ended_at']);
        // an ended import takes nothing more
        $this->assertAnswer($this->progress($id, ['state' => 'running', 'folders_total' => 10, 'folders_done' => 10, 'messages' => 999, 'bytes' => 1, 'errors' => 0]), ['state' => 'finished', 'state_reason' => null, 'go_on' => false]);
        self::assertSame(120, $service->get($actor, $tenant, $mailbox, $id)->messagesImported);

        $audit = $this->db->rows("SELECT action, actor_type, detail FROM audit_events WHERE action LIKE 'mailbox.import%' ORDER BY id");
        self::assertSame(['mailbox.import_created', 'mailbox.import_signed_in', 'mailbox.import_paused', 'mailbox.import_resumed', 'mailbox.import_paused', 'mailbox.import_resumed', 'mailbox.import_finished'], array_column($audit, 'action'));
        self::assertSame(['system', 'system'], [$audit[4]['actor_type'], $audit[6]['actor_type']]);
        self::assertSame(['import' => $id, 'from' => 'queued', 'reason' => 'quota_full'], json_decode((string) $audit[4]['detail'], true));
        self::assertSame(['import' => $id, 'messages' => 120, 'errors' => 1], json_decode((string) $audit[6]['detail'], true));
        foreach (array_column($audit, 'detail') as $detail) {
            self::assertStringNotContainsString(self::REFRESH, (string) $detail);
        }
    }

    public function testAFailedImportEndsWithItsReason(): void
    {
        ['import' => $id] = $this->queuedImport();
        $this->assertAnswer($this->progress($id, ['state' => 'failed', 'reason' => 'ledger_damaged', 'folders_total' => 0, 'folders_done' => 0, 'messages' => 0, 'bytes' => 0, 'errors' => 0, 'last_error' => "the import's ledger in the mailbox is damaged"]), ['state' => 'failed', 'state_reason' => 'ledger_damaged', 'go_on' => false]);
        $row = $this->db->row('SELECT state, refresh_token_sealed, ended_at FROM mailbox_imports WHERE public_id = ?', [$id]);
        self::assertSame(['failed', null], [$row['state'], $row['refresh_token_sealed']]);
        self::assertNotNull($row['ended_at']);
        self::assertSame(['import' => $id, 'reason' => 'ledger_damaged'], json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'mailbox.import_failed'"), true));
    }

    public function testWhatTheCallRefuses(): void
    {
        ['import' => $id] = $this->queuedImport();
        $ok = ['state' => 'running', 'folders_total' => 0, 'folders_done' => 0, 'messages' => 0, 'bytes' => 0, 'errors' => 0];
        self::assertSame([404, 'not_found'], $this->answer($this->progress('mim_00000000000000000000000000', $ok)));
        self::assertSame(401, $this->progress($id, $ok, token: 'mailkern-wrong-service-token-0123456789abcdef')->status);
        self::assertSame(404, $this->progress($id, $ok, port: 8080)->status, 'not on the public port');
        foreach ([
            $ok + ['source_id' => 'AAMk'],
            array_replace($ok, ['messages' => -1]),
            array_replace($ok, ['state' => 'cancelled']),
            $ok + ['reason' => 'Not A Code'],
            $ok + ['last_error' => str_repeat('x', 256)],
            array_diff_key($ok, ['bytes' => 0]),
        ] as $i => $body) {
            self::assertSame(422, $this->progress($id, $body)->status, "case $i");
        }
        self::assertSame(415, $this->internal('POST', "/internal/v1/mailbox-imports/$id/progress", 'state=running', ['content-type' => 'application/x-www-form-urlencoded'])->status);
        self::assertSame('queued', $this->db->value('SELECT state FROM mailbox_imports WHERE public_id = ?', [$id]));
    }

    public function testTheGoClientsExampleAnswerMatchesTheContract(): void
    {
        $file = dirname(__DIR__, 2) . '/mailserver/internal/controlplane/testdata/import-progress.json';
        $op = $this->spec->operation('internalImportProgress');
        $errors = (new SchemaValidator())->errors(json_decode((string) file_get_contents($file), false, 16, JSON_THROW_ON_ERROR), $op->responses['200'] ?? []);
        self::assertSame([], $errors);
    }

    /** @return array{tenant: string, mailbox: string, import: string} */
    private function queuedImport(): array
    {
        $tenant = $this->tenant('Mail Co');
        $actor = $this->operatorActor();
        $this->services->mailDomainService()->create($actor, $tenant->publicId, ['domain' => 'mail.example.com']);
        $mailbox = $this->services->mailboxService()->create($actor, $tenant->publicId, ['address' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD])->publicId;
        $import = $this->services->mailboxImportService()->create($actor, $tenant->publicId, $mailbox, ['source' => 'microsoft_365']);
        $this->source->approve('FAKE-0001', self::REFRESH, 'person@source.example');
        $this->services->mailboxImportService()->checkSignIns();
        return ['tenant' => $tenant->publicId, 'mailbox' => $mailbox, 'import' => $import->publicId];
    }

    /** @param array<string, mixed> $body */
    private function progress(string $id, array $body, string $token = self::SERVICE_TOKEN, int $port = InternalApi::DEFAULT_PORT): Response
    {
        return $this->internal('POST', "/internal/v1/mailbox-imports/$id/progress", json_encode($body, JSON_THROW_ON_ERROR), ['content-type' => 'application/json'], $token, $port);
    }

    /** @param array<string, string> $headers */
    private function internal(string $method, string $path, string $body, array $headers, string $token = self::SERVICE_TOKEN, int $port = InternalApi::DEFAULT_PORT): Response
    {
        $headers['authorization'] = 'Bearer ' . $token;
        return $this->services->httpKernel()->handle(new Request($method, $path, 'int-' . bin2hex(random_bytes(4)), $headers, [], $body, [], [], '172.18.0.5', $port));
    }

    /** @param array{state: string, state_reason: ?string, go_on: bool} $want */
    private function assertAnswer(Response $r, array $want): void
    {
        self::assertSame(200, $r->status, $r->body);
        self::assertSame($want, $r->data());
        $errors = (new SchemaValidator())->errors(json_decode($r->body, false, 16, JSON_THROW_ON_ERROR), $this->spec->operation('internalImportProgress')->responses['200'] ?? []);
        self::assertSame([], $errors, $r->body);
    }

    /** @return array{0: int, 1: ?string} */
    private function answer(Response $response): array
    {
        return [$response->status, $response->data()['code'] ?? null];
    }
}
