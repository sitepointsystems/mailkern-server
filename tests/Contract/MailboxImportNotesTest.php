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
use Mailkern\MailServer\Import\MicrosoftDeviceCode;
use Mailkern\MailServer\InternalApi;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeMailImportSource;
use Mailkern\Tests\Support\AppTestCase;

/**
 * A Microsoft 365 import that brings the notes too (#1697 slice S2b): "notes" in brings on the create, over HTTP and
 * MCP; the sign-in, its polls and the engine's queue say so, and the engine's counts, by name, are kept beside the other
 * kinds' and shown. An import of the mail and the contacts asks nothing new.
 */
final class MailboxImportNotesTest extends AppTestCase
{
    private const string SERVICE_TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string REFRESH = 'refresh-0.AAAA-example-token-value-never-shown';
    private const array RUN = ['state' => 'running', 'folders_total' => 12, 'folders_done' => 12, 'messages' => 40, 'bytes' => 1000, 'errors' => 0];

    private FakeMailImportSource $source;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::SERVICE_TOKEN]), $this->clock);
        $this->source = new FakeMailImportSource($this->clock);
        $this->services->useMailImportSources(FakeMailImportSource::sources($this->source));
    }

    public function testAnImportWithEveryKindAsksForTheNotesAndCountsThem(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant);
        $secret = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/imports";
        $all = ['mail', 'contacts', 'calendar', 'notes'];

        $created = $this->http('POST', $base, $secret, ['source' => 'microsoft_365', 'brings' => array_reverse($all)]);
        self::assertSame(201, $created->status, $created->body);
        self::assertStringContainsString('"notes":{"imported":0,"left_out":0,"reasons":{},"lost":{},"skipped_folders":{}}', $created->body, 'no counts by name are {}, never []');
        $id = $created->data()['id'];
        self::assertSame($all, $created->data()['brings']);
        self::assertSame(['FAKE-0001' => true], $this->source->notes);
        $this->source->approve('FAKE-0001', self::REFRESH, 'person@source.example');
        self::assertSame(['signed_in' => 1, 'failed' => 0, 'waiting' => 0], $this->services->mailboxImportService()->checkSignIns());
        self::assertSame([true], $this->source->polledNotes);

        $queue = $this->internal('GET', '/internal/v1/mailbox-imports', '');
        $spec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
        self::assertSame([], (new SchemaValidator())->errors(json_decode($queue->body, false, 16, JSON_THROW_ON_ERROR), $spec->operation('internalImportQueue')->responses['200'] ?? []), $queue->body);
        self::assertSame($all, $queue->data()['imports'][0]['brings'] ?? null);

        // each kind's counts are its own: a report of one leaves the other's as they were
        $notes = ['imported' => 7, 'left_out' => 2, 'reasons' => ['too_large' => 2], 'lost' => ['attachments' => 3], 'skipped_folders' => ['notes' => 1]];
        $calendar = ['imported' => 4, 'left_out' => 1, 'reasons' => ['full' => 1], 'lost' => ['attachments' => 1], 'skipped_calendars' => ['shared' => 1]];
        $this->assertProgress($id, self::RUN + ['calendar' => $calendar]);
        $this->assertProgress($id, self::RUN + ['notes' => $notes]);
        $this->assertProgress($id, self::RUN);
        $got = $this->http('GET', "$base/$id", $secret);
        $this->assertMatchesResponseSchema('mailbox_imports.get', 200, $got->data());
        self::assertSame([$calendar, $notes], [$got->data()['progress']['calendar'], $got->data()['progress']['notes']]);

        $this->assertProgress($id, ['state' => 'finished'] + self::RUN + ['notes' => ['imported' => 9, 'left_out' => 0]]);
        $detail = json_decode((string) $this->db->value('SELECT detail FROM audit_events WHERE action = ?', ['mailbox.import_finished']), true);
        self::assertSame(['imported' => 9, 'left_out' => 0], $detail['notes']);
    }

    public function testAnImportWithoutTheNotesIsAsItWas(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant);
        $actor = $this->operatorActor();
        $service = $this->services->mailboxImportService();
        $import = $service->create($actor, $tenant->publicId, $mailbox, ['source' => 'microsoft_365', 'brings' => ['mail', 'contacts']]);
        $this->source->approve('FAKE-0001', self::REFRESH, 'person@source.example');
        $service->checkSignIns();
        self::assertSame([['FAKE-0001' => false], [false]], [$this->source->notes, $this->source->polledNotes]);
        self::assertSame(['mail', 'contacts'], $this->internal('GET', '/internal/v1/mailbox-imports', '')->data()['imports'][0]['brings'] ?? null);
        $this->assertProgress($import->publicId, self::RUN + ['notes' => ['imported' => 3, 'left_out' => 0]]);
        self::assertNull($service->get($actor, $tenant->publicId, $mailbox, $import->publicId)->toApi()['progress']['notes']);
    }

    public function testOnlyMicrosoft365BringsTheNotes(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant);
        $secret = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['secret'];
        foreach ([
            ['source' => 'microsoft_365', 'brings' => ['notes']],
            ['source' => 'imap', 'imap' => ['host' => 'imap.example.com', 'username' => 'person', 'password' => 'a-password'], 'brings' => ['mail', 'notes']],
        ] as $i => $body) {
            self::assertSame(422, $this->http('POST', "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/imports", $secret, $body)->status, "case $i");
        }
        self::assertSame([], $this->source->handles, 'no sign-in started');
    }

    public function testTheToolOverMcpTakesItAndTheAppTestAsksForIt(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant);
        $actor = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['actor'];
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'mailbox_imports_create', 'arguments' => [
            'tenant' => $tenant->publicId, 'mailbox' => $mailbox, 'source' => 'microsoft_365', 'brings' => ['mail', 'notes'],
        ]]], $actor);
        $result = json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        self::assertFalse($result['isError'] ?? false, json_encode($result));
        self::assertSame(['mail', 'notes'], $result['structuredContent']['brings'] ?? null);
        self::assertSame([['FAKE-0001' => false], ['FAKE-0001' => true]], [$this->source->calendars, $this->source->notes]);
        self::assertContains('https://graph.microsoft.com/ShortNotes.Read', explode(' ', MicrosoftDeviceCode::SCOPE));
    }

    /** @param array<string, mixed> $body */
    private function assertProgress(string $id, array $body): void
    {
        $r = $this->internal('POST', "/internal/v1/mailbox-imports/$id/progress", json_encode($body, JSON_THROW_ON_ERROR));
        self::assertSame(200, $r->status, $r->body);
    }

    private function internal(string $method, string $path, string $body): Response
    {
        $headers = ['authorization' => 'Bearer ' . self::SERVICE_TOKEN, 'content-type' => 'application/json'];
        return $this->services->httpKernel()->handle(new Request($method, $path, 'int-' . bin2hex(random_bytes(4)), $headers, [], $body, [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
    }

    private function mailbox(Tenant $tenant): string
    {
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        return $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'one@mail.example.com', 'password' => 'mailkern-first-password'])->publicId;
    }
}
