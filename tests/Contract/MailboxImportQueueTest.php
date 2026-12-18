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
 * The import engine's queue (M8.5 slice I3, #897): GET /internal/v1/mailbox-imports lists the imports to run (queued
 * or running, holding a token, without any secret), and POST /internal/v1/mailbox-imports/{id}/token hands one its
 * refresh token for the run, only while it is to run.
 */
final class MailboxImportQueueTest extends AppTestCase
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

    public function testTheQueueListsTheImportsToRunWithoutSecrets(): void
    {
        self::assertSame(['imports' => []], $this->queue()->data());
        ['tenant' => $tenant, 'mailbox' => $mailbox, 'import' => $id] = $this->queuedImport();
        $r = $this->queue();
        self::assertSame(200, $r->status, $r->body);
        $this->assertSchema($r, 'internalImportQueue');
        $stores = $this->db->row('SELECT t.mail_store_id, m.store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.public_id = ?', [$mailbox]);
        self::assertSame(['imports' => [[
            'id' => $id, 'source' => 'microsoft_365', 'tenant_store_id' => $stores['mail_store_id'], 'mailbox_store_id' => $stores['store_id'], 'account' => 'person@source.example',
        ]]], $r->data());
        self::assertStringNotContainsString(self::REFRESH, $r->body);

        // running is still listed (mk-mail picks it up again after a restart); paused is not
        $this->progress($id, 'running');
        self::assertCount(1, $this->queue()->data()['imports']);
        $this->services->mailboxImportService()->pause($this->operatorActor(), $tenant, $mailbox, $id);
        self::assertSame(['imports' => []], $this->queue()->data());
        $this->services->mailboxImportService()->resume($this->operatorActor(), $tenant, $mailbox, $id);
        self::assertCount(1, $this->queue()->data()['imports']);
        // nor is one waiting for its sign-in, or ended
        $this->services->mailboxImportService()->cancel($this->operatorActor(), $tenant, $mailbox, $id);
        self::assertSame(['imports' => []], $this->queue()->data());
    }

    /** #1095: an import that signed in with its tenant's own app names it, with a tenant or without. */
    public function testTheQueueNamesTheAppAnImportSignedInWith(): void
    {
        ['import' => $id] = $this->queuedImport();
        self::assertArrayNotHasKey('app', $this->queue()->data()['imports'][0]);
        foreach (['aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee', null] as $directory) {
            $this->db->update('mailbox_imports', ['m365_client_id' => '11111111-2222-3333-4444-555555555555', 'm365_tenant' => $directory], ['public_id' => $id]);
            $r = $this->queue();
            $this->assertSchema($r, 'internalImportQueue');
            self::assertSame(['client_id' => '11111111-2222-3333-4444-555555555555', 'tenant' => $directory], $r->data()['imports'][0]['app'] ?? null);
        }
    }

    public function testTheTokenIsHandedOverOnlyWhileTheImportIsToRun(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox, 'import' => $id] = $this->queuedImport();
        $r = $this->token($id);
        self::assertSame(200, $r->status, $r->body);
        self::assertSame(['refresh_token' => self::REFRESH], $r->data());
        self::assertSame('no-store', $r->headers['Cache-Control'] ?? $r->headers['cache-control'] ?? null);
        $this->assertSchema($r, 'internalImportToken');
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE detail LIKE ?", ['%' . self::REFRESH . '%']));

        $this->services->mailboxImportService()->pause($this->operatorActor(), $tenant, $mailbox, $id);
        self::assertSame([404, 'no_token'], $this->answer($this->token($id)));
        $this->services->mailboxImportService()->resume($this->operatorActor(), $tenant, $mailbox, $id);
        self::assertSame(200, $this->token($id)->status);
        $this->progress($id, 'finished');
        self::assertSame([404, 'no_token'], $this->answer($this->token($id)));

        self::assertSame([404, 'not_found'], $this->answer($this->token('mim_00000000000000000000000000')));
        self::assertSame(401, $this->internal('POST', "/internal/v1/mailbox-imports/$id/token", '{}', 'mailkern-wrong-service-token-0123456789abcdef')->status);
        self::assertSame(404, $this->internal('POST', "/internal/v1/mailbox-imports/$id/token", '{}', port: 8080)->status, 'not on the public port');
        self::assertSame(401, $this->internal('GET', '/internal/v1/mailbox-imports', '', 'mailkern-wrong-service-token-0123456789abcdef')->status);
    }

    public function testTheGoClientsExampleQueueMatchesTheContract(): void
    {
        $file = dirname(__DIR__, 2) . '/mailserver/internal/controlplane/testdata/import-queue.json';
        $errors = (new SchemaValidator())->errors(json_decode((string) file_get_contents($file), false, 16, JSON_THROW_ON_ERROR), $this->spec->operation('internalImportQueue')->responses['200'] ?? []);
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
        // waiting for the sign-in: not to run yet
        self::assertSame(['imports' => []], $this->queue()->data());
        self::assertSame([404, 'no_token'], $this->answer($this->token($import->publicId)));
        $this->source->approve('FAKE-0001', self::REFRESH, 'person@source.example');
        $this->services->mailboxImportService()->checkSignIns();
        return ['tenant' => $tenant->publicId, 'mailbox' => $mailbox, 'import' => $import->publicId];
    }

    private function queue(): Response
    {
        return $this->internal('GET', '/internal/v1/mailbox-imports', '');
    }

    private function token(string $id): Response
    {
        return $this->internal('POST', "/internal/v1/mailbox-imports/$id/token", '{}');
    }

    private function progress(string $id, string $state): void
    {
        $body = json_encode(['state' => $state, 'folders_total' => 1, 'folders_done' => 0, 'messages' => 0, 'bytes' => 0, 'errors' => 0], JSON_THROW_ON_ERROR);
        $r = $this->internal('POST', "/internal/v1/mailbox-imports/$id/progress", $body);
        self::assertSame(200, $r->status, $r->body);
    }

    private function internal(string $method, string $path, string $body, string $token = self::SERVICE_TOKEN, int $port = InternalApi::DEFAULT_PORT): Response
    {
        $headers = ['authorization' => 'Bearer ' . $token, 'content-type' => 'application/json'];
        return $this->services->httpKernel()->handle(new Request($method, $path, 'int-' . bin2hex(random_bytes(4)), $headers, [], $body, [], [], '172.18.0.5', $port));
    }

    private function assertSchema(Response $r, string $operation): void
    {
        $errors = (new SchemaValidator())->errors(json_decode($r->body, false, 16, JSON_THROW_ON_ERROR), $this->spec->operation($operation)->responses['200'] ?? []);
        self::assertSame([], $errors, $r->body);
    }

    /** @return array{0: int, 1: ?string} */
    private function answer(Response $response): array
    {
        return [$response->status, $response->data()['code'] ?? null];
    }
}
