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
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeMailImportSource;
use Mailkern\Tests\Support\AppTestCase;

/**
 * A Microsoft 365 import of the Online Archive too (#1117, slice G2 of the plan "Import the Microsoft 365 Online
 * Archive"): include_archive on the create, over HTTP and MCP; the sign-in and its polls ask for the archive, the
 * engine's queue says it brings it, the engine's count of the archive's messages is kept apart, the audit says so,
 * and Microsoft's "an administrator has to consent first" ends the import with admin_consent_required. An import that
 * does not ask for it is as before in every call, answer and audit entry.
 */
final class MailboxImportArchiveTest extends AppTestCase
{
    private const string SERVICE_TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string MAILBOX_PASSWORD = 'mailkern-first-password';
    private const string REFRESH = 'refresh-0.AAAA-example-token-value-never-shown';

    private FakeMailImportSource $source;
    private OpenApi $internalSpec;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::SERVICE_TOKEN]), $this->clock);
        $this->source = new FakeMailImportSource($this->clock);
        $this->services->useMailImportSources(FakeMailImportSource::sources($this->source));
        $this->internalSpec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
    }

    public function testAnImportWithTheArchiveAsksForItAndCountsItApart(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant, 'one@mail.example.com');
        $secret = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/imports";

        $created = $this->http('POST', $base, $secret, ['source' => 'microsoft_365', 'include_archive' => true]);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('mailbox_imports.create', 201, $created->data());
        $id = $created->data()['id'];
        self::assertSame([true, 0], [$created->data()['include_archive'], $created->data()['progress']['archive_messages']]);
        self::assertSame(['FAKE-0001' => true], $this->source->archives, 'the sign-in asked for the archive');

        $this->source->approve('FAKE-0001', self::REFRESH, 'person@source.example');
        self::assertSame(['signed_in' => 1, 'failed' => 0, 'waiting' => 0], $this->services->mailboxImportService()->checkSignIns());
        self::assertSame([true], $this->source->polledArchives, 'and so did its poll');

        // the queue says it brings the archive, within the contract
        $queue = $this->internal('GET', '/internal/v1/mailbox-imports', '');
        $this->assertInternalSchema($queue, 'internalImportQueue');
        self::assertSame(['mail', 'archive'], $queue->data()['imports'][0]['brings'] ?? null);

        // the engine's count of the archive's messages is kept; a report without it leaves it as it was
        $this->assertProgress($id, ['state' => 'running', 'folders_total' => 12, 'folders_done' => 3, 'messages' => 40, 'bytes' => 1000, 'errors' => 0, 'archive_messages' => 15]);
        self::assertSame(15, $this->http('GET', "$base/$id", $secret)->data()['progress']['archive_messages']);
        $this->assertProgress($id, ['state' => 'running', 'folders_total' => 12, 'folders_done' => 4, 'messages' => 41, 'bytes' => 1100, 'errors' => 0]);
        self::assertSame(15, $this->http('GET', "$base/$id", $secret)->data()['progress']['archive_messages']);
        // never more than the messages
        $this->assertProgress($id, ['state' => 'running', 'folders_total' => 12, 'folders_done' => 4, 'messages' => 41, 'bytes' => 1100, 'errors' => 0, 'archive_messages' => 99]);
        self::assertSame(41, $this->http('GET', "$base/$id", $secret)->data()['progress']['archive_messages']);
        $this->assertProgress($id, ['state' => 'finished', 'folders_total' => 12, 'folders_done' => 12, 'messages' => 60, 'bytes' => 2000, 'errors' => 0, 'archive_messages' => 25]);
        $got = $this->http('GET', "$base/$id", $secret);
        $this->assertMatchesResponseSchema('mailbox_imports.get', 200, $got->data());
        self::assertSame(['finished', 60, 25], [$got->data()['state'], $got->data()['progress']['messages'], $got->data()['progress']['archive_messages']]);

        $audit = $this->audit();
        self::assertSame(['mailbox.import_created', 'mailbox.import_signed_in', 'mailbox.import_finished'], array_column($audit, 'action'));
        self::assertSame(['import' => $id, 'source' => 'microsoft_365', 'include_archive' => true], $audit[0]['detail']);
        self::assertSame(['import' => $id, 'source' => 'microsoft_365', 'account' => 'person@source.example', 'include_archive' => true], $audit[1]['detail']);
        self::assertSame(['import' => $id, 'messages' => 60, 'errors' => 0, 'include_archive' => true, 'archive_messages' => 25], $audit[2]['detail']);
    }

    /** The acceptance: an import that does not tick it is as before, in the sign-in, the queue, the count and the audit. */
    public function testWithoutItNothingChanges(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant, 'one@mail.example.com');
        $actor = $this->operatorActor();
        $service = $this->services->mailboxImportService();
        foreach ([[], ['include_archive' => false]] as $n => $extra) {
            $import = $service->create($actor, $tenant->publicId, $mailbox, ['source' => 'microsoft_365'] + $extra);
            self::assertFalse($import->includeArchive);
            if ($n === 0) {
                $service->cancel($actor, $tenant->publicId, $mailbox, $import->publicId);
                $this->tick();
            }
        }
        self::assertSame(['FAKE-0001' => false, 'FAKE-0002' => false], $this->source->archives);
        $this->source->approve('FAKE-0002', self::REFRESH, 'person@source.example');
        $service->checkSignIns();
        self::assertSame([false], $this->source->polledArchives);
        $queue = $this->internal('GET', '/internal/v1/mailbox-imports', '');
        self::assertArrayNotHasKey('brings', $queue->data()['imports'][0]);
        // a count of the archive for an import that did not ask for it is not taken
        $this->assertProgress($import->publicId, ['state' => 'finished', 'folders_total' => 8, 'folders_done' => 8, 'messages' => 7, 'bytes' => 700, 'errors' => 0, 'archive_messages' => 3]);
        $done = $service->get($actor, $tenant->publicId, $mailbox, $import->publicId);
        self::assertSame([false, 0], [$done->includeArchive, $done->archiveMessagesImported]);
        foreach ($this->audit() as $entry) {
            self::assertArrayNotHasKey('include_archive', $entry['detail'], $entry['action']);
            self::assertArrayNotHasKey('archive_messages', $entry['detail'], $entry['action']);
        }
    }

    /** The consent refusal: Microsoft asks an administrator first, and the import ends with the reason that says so. */
    public function testAnAdministratorsConsentEndsTheSignInWithItsReason(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant, 'one@mail.example.com');
        $actor = $this->operatorActor();
        $service = $this->services->mailboxImportService();
        $import = $service->create($actor, $tenant->publicId, $mailbox, ['source' => 'microsoft_365', 'include_archive' => true]);
        $this->source->needsAdminConsent('FAKE-0001');
        self::assertSame(['signed_in' => 0, 'failed' => 1, 'waiting' => 0], $service->checkSignIns());
        $ended = $service->get($actor, $tenant->publicId, $mailbox, $import->publicId);
        self::assertSame(['failed', 'admin_consent_required', false], [$ended->state, $ended->stateReason, $ended->tokenHeld]);
        $this->assertMatchesResponseSchema('mailbox_imports.get', 200, $ended->toApi());
        self::assertSame(['import' => $import->publicId, 'reason' => 'admin_consent_required', 'include_archive' => true], $this->audit()[1]['detail']);
    }

    public function testWhatTheCreateRefuses(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant, 'one@mail.example.com');
        $secret = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/imports";
        $imap = ['host' => 'imap.example.com', 'username' => 'person', 'password' => 'a-password'];
        foreach ([
            ['source' => 'microsoft_365', 'include_archive' => 'yes'],
            ['source' => 'microsoft_365', 'include_archive' => 1],
            ['source' => 'imap', 'imap' => $imap, 'include_archive' => true],
        ] as $i => $body) {
            $r = $this->http('POST', $base, $secret, $body);
            self::assertSame(422, $r->status, "case $i: {$r->body}");
        }
        self::assertSame([], $this->source->handles, 'no sign-in started');
    }

    public function testTheToolOverMcpTakesIt(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant, 'one@mail.example.com');
        $actor = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['actor'];
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'mailbox_imports_create', 'arguments' => [
            'tenant' => $tenant->publicId, 'mailbox' => $mailbox, 'source' => 'microsoft_365', 'include_archive' => true,
        ]]], $actor);
        $result = json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        self::assertFalse($result['isError'] ?? false, json_encode($result));
        self::assertTrue($result['structuredContent']['include_archive'] ?? null);
        self::assertSame(['FAKE-0001' => true], $this->source->archives);
    }

    /** @param array<string, mixed> $body */
    private function assertProgress(string $id, array $body): void
    {
        $r = $this->internal('POST', "/internal/v1/mailbox-imports/$id/progress", json_encode($body, JSON_THROW_ON_ERROR));
        self::assertSame(200, $r->status, $r->body);
    }

    /** @return list<array{action: string, detail: array<string, mixed>}> */
    private function audit(): array
    {
        return array_map(static fn (array $r): array => ['action' => (string) $r['action'], 'detail' => json_decode((string) $r['detail'], true)],
            $this->db->rows("SELECT action, detail FROM audit_events WHERE action LIKE 'mailbox.import%' ORDER BY id"));
    }

    private function internal(string $method, string $path, string $body): Response
    {
        $headers = ['authorization' => 'Bearer ' . self::SERVICE_TOKEN, 'content-type' => 'application/json'];
        return $this->services->httpKernel()->handle(new Request($method, $path, 'int-' . bin2hex(random_bytes(4)), $headers, [], $body, [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
    }

    private function assertInternalSchema(Response $r, string $operation): void
    {
        self::assertSame(200, $r->status, $r->body);
        $errors = (new SchemaValidator())->errors(json_decode($r->body, false, 16, JSON_THROW_ON_ERROR), $this->internalSpec->operation($operation)->responses['200'] ?? []);
        self::assertSame([], $errors, $r->body);
    }

    private function mailbox(Tenant $tenant, string $address, string $domain = 'mail.example.com'): string
    {
        if ($this->db->value('SELECT COUNT(*) FROM mail_domains WHERE domain = ?', [$domain]) == 0) {
            $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => $domain]);
        }
        return $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => $address, 'password' => self::MAILBOX_PASSWORD])->publicId;
    }
}
