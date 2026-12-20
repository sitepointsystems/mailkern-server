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
use Mailkern\MailServer\Import\ImportKinds;
use Mailkern\MailServer\InternalApi;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeMailImportSource;
use Mailkern\Tests\Support\AppTestCase;

/**
 * A Microsoft 365 import that brings the contacts too (#1147 slice S4, the contacts only): brings on the create, over
 * HTTP and MCP; the sign-in and its polls ask for the contacts, the engine's queue says it brings them, the engine's
 * contact counts are kept and shown, and the audit says so. An import of the mail alone is as before in every call,
 * answer and audit entry, and asks for nothing new.
 */
final class MailboxImportContactsTest extends AppTestCase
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

    public function testAnImportWithTheContactsAsksForThemAndCountsThem(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant, 'one@mail.example.com');
        $secret = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/imports";

        // the order given does not matter; the answer is in the fixed order
        $created = $this->http('POST', $base, $secret, ['source' => 'microsoft_365', 'brings' => ['contacts', 'mail']]);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('mailbox_imports.create', 201, $created->data());
        $id = $created->data()['id'];
        self::assertSame(['mail', 'contacts'], $created->data()['brings']);
        self::assertSame(['imported' => 0, 'left_out' => 0], $created->data()['progress']['contacts']);
        self::assertSame(['FAKE-0001' => true], $this->source->contacts, 'the sign-in asked for the contacts');
        self::assertSame('mail,contacts', $this->db->value('SELECT brings FROM mailbox_imports WHERE public_id = ?', [$id]));

        $this->source->approve('FAKE-0001', self::REFRESH, 'person@source.example');
        self::assertSame(['signed_in' => 1, 'failed' => 0, 'waiting' => 0], $this->services->mailboxImportService()->checkSignIns());
        self::assertSame([true], $this->source->polledContacts, 'and so did its poll');

        // the queue says it brings the contacts, within the contract
        $queue = $this->internal('GET', '/internal/v1/mailbox-imports', '');
        $this->assertInternalSchema($queue, 'internalImportQueue');
        self::assertSame(['mail', 'contacts'], $queue->data()['imports'][0]['brings'] ?? null);

        // the engine's contact counts are kept; a report without them leaves them as they were
        $this->assertProgress($id, ['state' => 'running', 'folders_total' => 12, 'folders_done' => 12, 'messages' => 40, 'bytes' => 1000, 'errors' => 0, 'contacts' => ['imported' => 30, 'left_out' => 1]]);
        self::assertSame(['imported' => 30, 'left_out' => 1], $this->http('GET', "$base/$id", $secret)->data()['progress']['contacts']);
        $this->assertProgress($id, ['state' => 'running', 'folders_total' => 12, 'folders_done' => 12, 'messages' => 41, 'bytes' => 1100, 'errors' => 0]);
        self::assertSame(['imported' => 30, 'left_out' => 1], $this->http('GET', "$base/$id", $secret)->data()['progress']['contacts']);
        $this->assertProgress($id, ['state' => 'finished', 'folders_total' => 12, 'folders_done' => 12, 'messages' => 41, 'bytes' => 1100, 'errors' => 0, 'contacts' => ['imported' => 32, 'left_out' => 1]]);
        $got = $this->http('GET', "$base/$id", $secret);
        $this->assertMatchesResponseSchema('mailbox_imports.get', 200, $got->data());
        self::assertSame(['finished', ['imported' => 32, 'left_out' => 1]], [$got->data()['state'], $got->data()['progress']['contacts']]);

        $audit = $this->audit();
        self::assertSame(['mailbox.import_created', 'mailbox.import_signed_in', 'mailbox.import_finished'], array_column($audit, 'action'));
        self::assertSame(['import' => $id, 'source' => 'microsoft_365', 'brings' => ['mail', 'contacts']], $audit[0]['detail']);
        self::assertSame(['import' => $id, 'messages' => 41, 'errors' => 0, 'contacts' => ['imported' => 32, 'left_out' => 1]], $audit[2]['detail']);
    }

    /** The acceptance: an import with only the mail asks nothing new, in the sign-in, the queue, the counts and the audit. */
    public function testWithOnlyTheMailNothingChanges(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant, 'one@mail.example.com');
        $actor = $this->operatorActor();
        $service = $this->services->mailboxImportService();
        foreach ([[], ['brings' => ['mail']]] as $n => $extra) {
            $import = $service->create($actor, $tenant->publicId, $mailbox, ['source' => 'microsoft_365'] + $extra);
            self::assertSame([ImportKinds::MAIL], $import->brings);
            self::assertNull($import->toApi()['progress']['contacts']);
            self::assertNull($this->db->value('SELECT brings FROM mailbox_imports WHERE public_id = ?', [$import->publicId]), 'stored as an import from before');
            if ($n === 0) {
                $service->cancel($actor, $tenant->publicId, $mailbox, $import->publicId);
                $this->tick();
            }
        }
        self::assertSame(['FAKE-0001' => false, 'FAKE-0002' => false], $this->source->contacts);
        $this->source->approve('FAKE-0002', self::REFRESH, 'person@source.example');
        $service->checkSignIns();
        self::assertSame([false], $this->source->polledContacts);
        $queue = $this->internal('GET', '/internal/v1/mailbox-imports', '');
        self::assertArrayNotHasKey('brings', $queue->data()['imports'][0]);
        // contact counts for an import that does not bring them are not taken
        $this->assertProgress($import->publicId, ['state' => 'finished', 'folders_total' => 8, 'folders_done' => 8, 'messages' => 7, 'bytes' => 700, 'errors' => 0, 'contacts' => ['imported' => 3, 'left_out' => 0]]);
        $done = $service->get($actor, $tenant->publicId, $mailbox, $import->publicId);
        self::assertSame([[ImportKinds::MAIL], []], [$done->brings, $done->kindCounts]);
        self::assertNull($this->db->value('SELECT kind_counts FROM mailbox_imports WHERE public_id = ?', [$import->publicId]));
        foreach ($this->audit() as $entry) {
            self::assertArrayNotHasKey('brings', $entry['detail'], $entry['action']);
            self::assertArrayNotHasKey('contacts', $entry['detail'], $entry['action']);
        }
    }

    /** The contacts and the Online Archive together: both asked, both in the queue. */
    public function testTheContactsWithTheArchive(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant, 'one@mail.example.com');
        $service = $this->services->mailboxImportService();
        $service->create($this->operatorActor(), $tenant->publicId, $mailbox, ['source' => 'microsoft_365', 'include_archive' => true, 'brings' => ['mail', 'contacts']]);
        self::assertSame([['FAKE-0001' => true], ['FAKE-0001' => true]], [$this->source->archives, $this->source->contacts]);
        $this->source->approve('FAKE-0001', self::REFRESH, 'person@source.example');
        $service->checkSignIns();
        self::assertSame([[true], [true]], [$this->source->polledArchives, $this->source->polledContacts]);
        $queue = $this->internal('GET', '/internal/v1/mailbox-imports', '');
        $this->assertInternalSchema($queue, 'internalImportQueue');
        self::assertSame(['mail', 'contacts', 'archive'], $queue->data()['imports'][0]['brings'] ?? null);
    }

    public function testWhatTheCreateRefuses(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant, 'one@mail.example.com');
        $secret = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/imports";
        $imap = ['host' => 'imap.example.com', 'username' => 'person', 'password' => 'a-password'];
        foreach ([
            ['source' => 'microsoft_365', 'brings' => 'contacts'],
            ['source' => 'microsoft_365', 'brings' => []],
            ['source' => 'microsoft_365', 'brings' => ['contacts']],
            ['source' => 'microsoft_365', 'brings' => ['mail', 'mail']],
            ['source' => 'microsoft_365', 'brings' => ['mail', 'calendar']],
            ['source' => 'microsoft_365', 'brings' => ['mail', 1]],
            ['source' => 'imap', 'imap' => $imap, 'brings' => ['mail', 'contacts']],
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
            'tenant' => $tenant->publicId, 'mailbox' => $mailbox, 'source' => 'microsoft_365', 'brings' => ['mail', 'contacts'],
        ]]], $actor);
        $result = json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        self::assertFalse($result['isError'] ?? false, json_encode($result));
        self::assertSame(['mail', 'contacts'], $result['structuredContent']['brings'] ?? null);
        self::assertSame(['FAKE-0001' => true], $this->source->contacts);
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
