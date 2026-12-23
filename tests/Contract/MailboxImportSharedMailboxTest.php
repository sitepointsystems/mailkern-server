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
 * A Microsoft 365 import that reads a shared mailbox (#1855): source_mailbox on the create, over HTTP and MCP; the
 * sign-in, its polls, the engine's queue and the audit name it. An import without it is as it was.
 */
final class MailboxImportSharedMailboxTest extends AppTestCase
{
    private const string SERVICE_TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string SHARED = 'support@source.example';

    private FakeMailImportSource $source;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::SERVICE_TOKEN]), $this->clock);
        $this->source = new FakeMailImportSource($this->clock);
        $this->services->useMailImportSources(FakeMailImportSource::sources($this->source));
    }

    public function testTheSharedMailboxGoesFromTheCreateToTheQueue(): void
    {
        [$base, $secret] = $this->importsOf($this->tenant('Mail Co'));
        $created = $this->http('POST', $base, $secret, ['source' => 'microsoft_365', 'source_mailbox' => ' Support@Source.Example ']);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('mailbox_imports.create', 201, $created->data());
        self::assertSame([self::SHARED, null, ['mail']], [$created->data()['source_mailbox'], $created->data()['source_account'], $created->data()['brings']]);

        $this->source->approve('FAKE-0001', 'refresh-0.AAAA-example-token-value-never-shown', 'person@source.example');
        self::assertSame(['signed_in' => 1, 'failed' => 0, 'waiting' => 0], $this->services->mailboxImportService()->checkSignIns());
        self::assertSame([['FAKE-0001' => self::SHARED], [self::SHARED]], [$this->source->mailboxes, $this->source->polledMailboxes]);

        $queued = $this->queue()[0];
        self::assertSame([self::SHARED, 'person@source.example'], [$queued['shared_mailbox'] ?? null, $queued['account']]);
        self::assertArrayNotHasKey('brings', $queued, 'the mail alone');
        foreach (['mailbox.import_created', 'mailbox.import_signed_in'] as $action) {
            $detail = json_decode((string) $this->db->value('SELECT detail FROM audit_events WHERE action = ?', [$action]), true);
            self::assertSame(self::SHARED, $detail['source_mailbox'] ?? null, $action);
        }

        // the engine finds that the person has no access
        $r = $this->internal('POST', "/internal/v1/mailbox-imports/{$created->data()['id']}/progress", json_encode(['state' => 'failed', 'reason' => 'mailbox_refused', 'folders_total' => 0, 'folders_done' => 0, 'messages' => 0, 'bytes' => 0, 'errors' => 0], JSON_THROW_ON_ERROR));
        self::assertSame(200, $r->status, $r->body);
        $got = $this->http('GET', "$base/{$created->data()['id']}", $secret)->data();
        self::assertSame(['failed', 'mailbox_refused', false], [$got['state'], $got['state_reason'], $got['token_held']]);
    }

    public function testAnImportWithoutItIsAsItWas(): void
    {
        [$base, $secret] = $this->importsOf($this->tenant('Mail Co'));
        $created = $this->http('POST', $base, $secret, ['source' => 'microsoft_365']);
        self::assertSame(201, $created->status, $created->body);
        self::assertNull($created->data()['source_mailbox']);
        $this->source->approve('FAKE-0001', 'refresh-0.AAAA-example-token-value-never-shown', 'person@source.example');
        $this->services->mailboxImportService()->checkSignIns();
        self::assertSame([['FAKE-0001' => null], [null]], [$this->source->mailboxes, $this->source->polledMailboxes]);
        self::assertArrayNotHasKey('shared_mailbox', $this->queue()[0]);
        self::assertStringNotContainsString('source_mailbox', (string) $this->db->value('SELECT detail FROM audit_events WHERE action = ?', ['mailbox.import_created']));
    }

    public function testWhatTheCreateRefuses(): void
    {
        [$base, $secret] = $this->importsOf($this->tenant('Mail Co'));
        $shared = ['source' => 'microsoft_365', 'source_mailbox' => self::SHARED];
        foreach ([
            ['source' => 'imap', 'imap' => ['host' => 'imap.example.com', 'username' => 'person', 'password' => 'a-password'], 'source_mailbox' => self::SHARED],
            ['source_mailbox' => ''] + $shared,
            ['source_mailbox' => 'support'] + $shared,
            ['source_mailbox' => 'support@source.example/messages'] + $shared,
            ['source_mailbox' => ['a@source.example']] + $shared,
            $shared + ['include_archive' => true],
            $shared + ['brings' => ['mail', 'contacts']],
            $shared + ['brings' => ['mail', 'calendar']],
            $shared + ['brings' => ['mail', 'notes']],
        ] as $i => $body) {
            $r = $this->http('POST', $base, $secret, $body);
            self::assertSame(422, $r->status, "case $i: {$r->body}");
            self::assertStringContainsString('/source_mailbox', $r->body, "case $i");
        }
        self::assertSame([], $this->source->handles, 'no sign-in started');
    }

    public function testTheToolOverMcpTakesIt(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant);
        $actor = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['actor'];
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'mailbox_imports_create', 'arguments' => [
            'tenant' => $tenant->publicId, 'mailbox' => $mailbox, 'source' => 'microsoft_365', 'source_mailbox' => self::SHARED,
        ]]], $actor);
        $result = json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        self::assertFalse($result['isError'] ?? false, json_encode($result));
        self::assertSame(self::SHARED, $result['structuredContent']['source_mailbox'] ?? null);
    }

    /** @return list<array<string, mixed>> the engine's queue, checked against its contract */
    private function queue(): array
    {
        $r = $this->internal('GET', '/internal/v1/mailbox-imports', '');
        $spec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
        self::assertSame([], (new SchemaValidator())->errors(json_decode($r->body, false, 16, JSON_THROW_ON_ERROR), $spec->operation('internalImportQueue')->responses['200'] ?? []), $r->body);
        return $r->data()['imports'];
    }

    private function internal(string $method, string $path, string $body): Response
    {
        $headers = ['authorization' => 'Bearer ' . self::SERVICE_TOKEN, 'content-type' => 'application/json'];
        return $this->services->httpKernel()->handle(new Request($method, $path, 'int-' . bin2hex(random_bytes(4)), $headers, [], $body, [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
    }

    /** @return array{0: string, 1: string} the path of a new mailbox's imports, and a key's secret for them */
    private function importsOf(Tenant $tenant): array
    {
        $mailbox = $this->mailbox($tenant);
        return ["/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/imports", $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['secret']];
    }

    private function mailbox(Tenant $tenant): string
    {
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        return $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'one@mail.example.com', 'password' => 'mailkern-first-password'])->publicId;
    }
}
