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
use Mailkern\MailServer\Import\MicrosoftDeviceCode;
use Mailkern\MailServer\InternalApi;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeMailImportSource;
use Mailkern\Tests\Support\AppTestCase;

/**
 * A Microsoft 365 import that brings the calendars too (#1697 slice S4): "calendar" in brings on the create, over HTTP
 * and MCP; the sign-in and its polls ask for the calendars and for no kind the import does not bring, the engine's
 * queue says it brings them, and the engine's counts, by name, are kept beside the contacts' and shown. An import from
 * before, of the mail and the contacts, is as it was.
 */
final class MailboxImportCalendarTest extends AppTestCase
{
    private const string SERVICE_TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string REFRESH = 'refresh-0.AAAA-example-token-value-never-shown';
    private const array RUN = ['state' => 'running', 'folders_total' => 12, 'folders_done' => 12, 'messages' => 40, 'bytes' => 1000, 'errors' => 0];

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

    public function testAnImportWithEveryKindAsksForThemAndCountsThem(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant);
        $secret = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/imports";

        $created = $this->http('POST', $base, $secret, ['source' => 'microsoft_365', 'brings' => ['calendar', 'mail', 'contacts']]);
        self::assertSame(201, $created->status, $created->body);
        // data() reads {} as [], so the schema is checked below, once there are counts by name
        self::assertStringContainsString('"calendar":{"imported":0,"left_out":0,"reasons":{},"lost":{},"skipped_calendars":{}}', $created->body, 'no counts by name are {}, never []');
        $id = $created->data()['id'];
        self::assertSame(['mail', 'contacts', 'calendar'], $created->data()['brings']);
        self::assertSame('mail,contacts,calendar', $this->db->value('SELECT brings FROM mailbox_imports WHERE public_id = ?', [$id]));
        self::assertSame([['FAKE-0001' => true], ['FAKE-0001' => true]], [$this->source->contacts, $this->source->calendars]);

        $this->source->approve('FAKE-0001', self::REFRESH, 'person@source.example');
        self::assertSame(['signed_in' => 1, 'failed' => 0, 'waiting' => 0], $this->services->mailboxImportService()->checkSignIns());
        self::assertSame([[true], [true]], [$this->source->polledContacts, $this->source->polledCalendars]);

        $queue = $this->internal('GET', '/internal/v1/mailbox-imports', '');
        $errors = (new SchemaValidator())->errors(json_decode($queue->body, false, 16, JSON_THROW_ON_ERROR), $this->internalSpec->operation('internalImportQueue')->responses['200'] ?? []);
        self::assertSame([], $errors, $queue->body);
        self::assertSame(['mail', 'contacts', 'calendar'], $queue->data()['imports'][0]['brings'] ?? null);

        // each kind's counts are its own: a report of one leaves the other's as they were
        $calendar = ['imported' => 7, 'left_out' => 2, 'reasons' => ['full' => 2], 'lost' => ['attachments' => 3], 'skipped_calendars' => ['shared' => 1]];
        $this->assertProgress($id, self::RUN + ['contacts' => ['imported' => 30, 'left_out' => 1]]);
        $this->assertProgress($id, self::RUN + ['calendar' => $calendar]);
        $this->assertProgress($id, self::RUN);
        $got = $this->http('GET', "$base/$id", $secret);
        $this->assertMatchesResponseSchema('mailbox_imports.get', 200, $got->data());
        self::assertSame([['imported' => 30, 'left_out' => 1], $calendar], [$got->data()['progress']['contacts'], $got->data()['progress']['calendar']]);

        // a later report replaces the names: what is no longer left out is not counted on
        $this->assertProgress($id, ['state' => 'finished'] + self::RUN + ['contacts' => ['imported' => 31, 'left_out' => 1], 'calendar' => ['imported' => 9, 'left_out' => 0]]);
        $got = $this->http('GET', "$base/$id", $secret)->data();
        self::assertSame(['finished', 31, ['imported' => 9, 'left_out' => 0, 'reasons' => [], 'lost' => [], 'skipped_calendars' => []]], [$got['state'], $got['progress']['contacts']['imported'], $got['progress']['calendar']]);

        $detail = fn (string $action): array => json_decode((string) $this->db->value('SELECT detail FROM audit_events WHERE action = ?', [$action]), true);
        self::assertSame(['mail', 'contacts', 'calendar'], $detail('mailbox.import_created')['brings']);
        self::assertSame([['imported' => 31, 'left_out' => 1], ['imported' => 9, 'left_out' => 0]], [$detail('mailbox.import_finished')['contacts'], $detail('mailbox.import_finished')['calendar']]);
    }

    /** The acceptance: an import with the mail and the contacts asks nothing new and takes no calendar counts. */
    public function testAnImportWithoutTheCalendarIsAsItWas(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant);
        $actor = $this->operatorActor();
        $service = $this->services->mailboxImportService();
        $import = $service->create($actor, $tenant->publicId, $mailbox, ['source' => 'microsoft_365', 'brings' => ['mail', 'contacts']]);
        $this->source->approve('FAKE-0001', self::REFRESH, 'person@source.example');
        $service->checkSignIns();
        self::assertSame([['FAKE-0001' => false], [false], [true]], [$this->source->calendars, $this->source->polledCalendars, $this->source->polledContacts]);
        self::assertSame(['mail', 'contacts'], $this->internal('GET', '/internal/v1/mailbox-imports', '')->data()['imports'][0]['brings'] ?? null);
        $this->assertProgress($import->publicId, self::RUN + ['calendar' => ['imported' => 3, 'left_out' => 0]]);
        $now = $service->get($actor, $tenant->publicId, $mailbox, $import->publicId);
        self::assertSame([ImportKinds::CONTACTS => ['imported' => 0, 'left_out' => 0]], $now->kindCounts);
        self::assertNull($now->toApi()['progress']['calendar']);
    }

    public function testOnlyMicrosoft365BringsTheCalendars(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant);
        $secret = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/imports";
        foreach ([
            ['source' => 'microsoft_365', 'brings' => ['calendar']],
            ['source' => 'microsoft_365', 'brings' => ['mail', 'calendar', 'calendar']],
            ['source' => 'imap', 'imap' => ['host' => 'imap.example.com', 'username' => 'person', 'password' => 'a-password'], 'brings' => ['mail', 'calendar']],
        ] as $i => $body) {
            self::assertSame(422, $this->http('POST', $base, $secret, $body)->status, "case $i");
        }
        self::assertSame([], $this->source->handles, 'no sign-in started');
    }

    public function testTheToolOverMcpTakesIt(): void
    {
        $tenant = $this->tenant('Mail Co');
        $mailbox = $this->mailbox($tenant);
        $actor = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['actor'];
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'mailbox_imports_create', 'arguments' => [
            'tenant' => $tenant->publicId, 'mailbox' => $mailbox, 'source' => 'microsoft_365', 'brings' => ['mail', 'calendar'],
        ]]], $actor);
        $result = json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        self::assertFalse($result['isError'] ?? false, json_encode($result));
        self::assertSame(['mail', 'calendar'], $result['structuredContent']['brings'] ?? null);
        self::assertSame([['FAKE-0001' => false], ['FAKE-0001' => true]], [$this->source->contacts, $this->source->calendars]);
    }

    /** The app test asks Microsoft for what the page's ticks ask as they open, and never for other people's calendars. */
    public function testTheAppTestAsksForEveryKind(): void
    {
        $scopes = explode(' ', MicrosoftDeviceCode::SCOPE);
        self::assertContains('https://graph.microsoft.com/Contacts.Read', $scopes);
        self::assertContains('https://graph.microsoft.com/Calendars.Read', $scopes);
        self::assertStringNotContainsString('Shared', MicrosoftDeviceCode::SCOPE);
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
