<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Role;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;

/**
 * Importing a calendar file (.ics) or a contacts file (.vcf) into a mailbox (M8.6, #471): calendars.import and
 * address_books.import, mailbox_imports:write (the owners'), the file handed to mk-mail base64 encoded (a fake here;
 * its Go side is tested in internal/pimimport, internal/caldav, internal/carddav and internal/pim), the answer as the
 * API says it, the audit without the file's content, and both as MCP tools.
 */
final class PimImportApiTest extends AppTestCase
{
    private const string CAL = '0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d';
    private const string BOOK = '1a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d';
    private const string ICS = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//EN\r\nBEGIN:VEVENT\r\nUID:a\r\nDTSTAMP:20270101T000000Z\r\nSUMMARY:Private plans\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n";
    private const string VCF = "BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Ann Example\r\nEND:VCARD\r\n";

    private FakeMailboxData $mail;

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeMailboxData();
        $this->services->useMailboxData($this->mail);
    }

    /** @return array<string, mixed> mk-mail's answer to an import */
    private static function answer(string $into = self::CAL, bool $created = false, array $counts = ['created' => 3, 'existing' => 1, 'invalid' => 1, 'unsupported' => 1]): array
    {
        return [
            'into' => ['id' => $into, 'display_name' => $created ? 'Holidays' : '', 'created' => $created],
            'objects' => 6, 'counts' => $counts, 'timezones' => 2,
            'problems' => [['position' => 4, 'line' => 30, 'type' => 'vevent', 'reason' => 'invalid'], ['position' => 5, 'line' => 41, 'type' => 'vfreebusy', 'reason' => 'unsupported'], ['position' => 6, 'reason' => 'not-a-reason']],
        ];
    }

    public function testOwnersOnly(): void
    {
        self::assertContains(Scope::MAILBOX_IMPORTS_WRITE, Role::scopes(Role::OWNER));
        self::assertNotContains(Scope::MAILBOX_IMPORTS_WRITE, Role::scopes(Role::MEMBER));
        self::assertNotContains(Scope::MAILBOX_IMPORTS_WRITE, Scope::DEFAULT);
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox";
        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($tenant, $role));
            self::assertSame(403, $this->httpAs($session, 'POST', "$base/calendars/import", ['data' => self::ICS])->status);
            self::assertSame(403, $this->httpAs($session, 'POST', "$base/address-books/import", ['data' => self::VCF])->status);
        }
        // a key that reads and answers calendars may not import; one of another tenant does not find the mailbox
        $calendars = $this->key($tenant, [Scope::CALENDARS_READ, Scope::CALENDARS_WRITE, Scope::CONTACTS_READ], 'Calendars')['secret'];
        self::assertSame(403, $this->http('POST', "$base/calendars/import", $calendars, ['data' => self::ICS])->status);
        $other = $this->key($this->tenant('Other'), [Scope::MAILBOX_IMPORTS_WRITE], 'Theirs')['secret'];
        self::assertSame(404, $this->http('POST', "$base/address-books/import", $other, ['data' => self::VCF])->status);
        self::assertSame([], $this->mail->calls, 'nothing refused reached mk-mail');
        $owner = $this->signIn($this->member($tenant, 'owner'));
        $this->mail->answer('calendars/import', 200, self::answer());
        self::assertSame(200, $this->httpAs($owner, 'POST', "$base/calendars/import", ['data' => self::ICS])->status);
    }

    public function testCalendarImport(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $store = $this->db->row('SELECT t.mail_store_id, m.store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.public_id = ?', [$mailbox]);
        $secret = $this->key($tenant, [Scope::MAILBOX_IMPORTS_WRITE], 'Importer')['secret'];
        $path = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/calendars/import";

        // into the default calendar: the file base64 encoded, the mailbox's address for its own meetings
        $this->mail->answer('calendars/import', 200, self::answer());
        $r = $this->http('POST', $path, $secret, ['data' => self::ICS]);
        self::assertSame(200, $r->status, $r->body);
        $this->assertMatchesResponseSchema('calendars.import', 200, $r->data());
        self::assertSame(['calendars/import', [
            'tenant' => $store['mail_store_id'], 'mailbox' => $store['store_id'],
            'data' => base64_encode(self::ICS), 'replace' => false, 'address' => 'inbox@lists.example',
        ]], $this->mail->calls[0]);
        $d = $r->data();
        self::assertSame([self::CAL, false, null, 6, 3, 1, 2, ['invalid' => 1, 'unsupported' => 1], 2], [$d['calendar_id'], $d['calendar_created'], $d['calendar_name'], $d['objects'], $d['created'], $d['existing'], $d['not_imported'], $d['reasons'], $d['timezones']]);
        self::assertCount(2, $d['problems'], 'a reason the API does not know is left out');
        self::assertSame(['position' => 4, 'line' => 30, 'type' => 'vevent', 'reason' => 'invalid'], $d['problems'][0]);
        // the audit has the counts and never the file
        $audit = $this->db->row("SELECT target_public_id, detail FROM audit_events WHERE action = 'mailbox.calendar_imported'");
        self::assertNotNull($audit);
        self::assertStringNotContainsString('Private plans', (string) $audit['detail']);
        $detail = json_decode((string) $audit['detail'], true);
        self::assertSame([self::CAL, strlen(self::ICS), 'skip', 3, 2], [$detail['calendar_id'], $detail['bytes'], $detail['on_conflict'], $detail['created'], $detail['not_imported']]);

        // into a new calendar, named, replacing; into a given calendar
        $this->mail->answer('calendars/import', 200, self::answer(self::CAL, true, ['created' => 6]));
        $r = $this->http('POST', $path, $secret, ['data' => self::ICS, 'new_calendar' => true, 'name' => ' Holidays ', 'on_conflict' => 'replace']);
        self::assertSame(200, $r->status, $r->body);
        self::assertSame([true, 'Holidays', 0, []], [$r->data()['calendar_created'], $r->data()['calendar_name'], $r->data()['not_imported'], (array) $r->data()['reasons']]);
        self::assertEquals(['new' => true, 'name' => 'Holidays', 'replace' => true], array_intersect_key(end($this->mail->calls)[1], ['new' => 1, 'name' => 1, 'replace' => 1]));
        $this->mail->answer('calendars/import', 200, self::answer());
        self::assertSame(200, $this->http('POST', $path, $secret, ['data' => self::ICS, 'calendar' => self::CAL])->status);
        self::assertSame(self::CAL, end($this->mail->calls)[1]['into']);

        // what is refused before mk-mail is asked
        $calls = count($this->mail->calls);
        foreach ([
            [], ['data' => ''], ['data' => self::ICS, 'calendar' => 'nope'], ['data' => self::ICS, 'calendar' => self::CAL, 'new_calendar' => true],
            ['data' => self::ICS, 'name' => 'Named'], ['data' => self::ICS, 'new_calendar' => true, 'name' => "a\nb"],
            ['data' => self::ICS, 'on_conflict' => 'merge'], ['data' => self::ICS, 'other' => 1],
            ['data' => str_repeat('x', 10 * 1024 * 1024 + 1)],
        ] as $bad) {
            self::assertSame(422, $this->http('POST', $path, $secret, $bad)->status, substr((string) json_encode($bad), 0, 80));
        }
        self::assertSame($calls, count($this->mail->calls));

        // mk-mail's refusals as the API says them
        $this->mail->answer('calendars/import', 422, ['error' => 'invalid_file', 'line' => 3, 'reason' => 'an END that closes no BEGIN']);
        $r = $this->http('POST', $path, $secret, ['data' => self::ICS]);
        self::assertSame([422, 'invalid_file'], [$r->status, $r->data()['errors'][0]['code'] ?? null], $r->body);
        self::assertStringContainsString('(line 3): an END that closes no BEGIN. Nothing was imported.', (string) $r->data()['errors'][0]['message']);
        $this->mail->answer('calendars/import', 404, ['error' => 'not_found']);
        self::assertSame(404, $this->http('POST', $path, $secret, ['data' => self::ICS, 'calendar' => self::CAL])->status);
        $this->mail->answer('calendars/import', 409, ['error' => 'too_many_calendars']);
        self::assertSame([409, 'too_many_calendars'], [($r = $this->http('POST', $path, $secret, ['data' => self::ICS, 'new_calendar' => true]))->status, $r->data()['code'] ?? null]);
        $this->mail->answer('calendars/import', 429, ['error' => 'busy']);
        self::assertSame(429, $this->http('POST', $path, $secret, ['data' => self::ICS])->status);
        $this->mail->answer('calendars/import', 503, ['error' => 'calendars_unavailable']);
        self::assertSame([503, 'calendars_unavailable'], [($r = $this->http('POST', $path, $secret, ['data' => self::ICS]))->status, $r->data()['code'] ?? null]);
        self::assertSame(3, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mailbox.calendar_imported'"), 'only what was imported is audited');
    }

    public function testContactsImport(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $secret = $this->key($tenant, [Scope::MAILBOX_IMPORTS_WRITE], 'Importer')['secret'];
        $path = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/address-books/import";
        $this->mail->answer('contacts/import', 200, ['into' => ['id' => self::BOOK, 'created' => false], 'objects' => 3, 'counts' => ['created' => 2, 'version_2_1' => 1], 'problems' => [['position' => 2, 'line' => 7, 'type' => 'vcard', 'reason' => 'version_2_1']]]);
        $r = $this->http('POST', $path, $secret, ['data' => self::VCF, 'address_book' => self::BOOK]);
        self::assertSame(200, $r->status, $r->body);
        $this->assertMatchesResponseSchema('address_books.import', 200, $r->data());
        self::assertSame(['contact_import', self::BOOK, 2, 1, ['version_2_1' => 1]], [$r->data()['object'], $r->data()['address_book_id'], $r->data()['created'], $r->data()['not_imported'], (array) $r->data()['reasons']]);
        $sent = end($this->mail->calls);
        self::assertSame(['contacts/import', self::BOOK, base64_encode(self::VCF)], [$sent[0], $sent[1]['into'], $sent[1]['data']]);
        self::assertArrayNotHasKey('address', $sent[1]);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mailbox.contacts_imported'"));
        // nothing could be imported into a new book, so none was made
        $this->mail->answer('contacts/import', 200, ['into' => ['id' => '', 'created' => false], 'objects' => 1, 'counts' => ['invalid' => 1], 'problems' => []]);
        $r = $this->http('POST', $path, $secret, ['data' => self::VCF, 'new_address_book' => true]);
        self::assertSame([200, null, false], [$r->status, $r->data()['address_book_id'], $r->data()['address_book_created']], $r->body);
        self::assertSame(422, $this->http('POST', $path, $secret, ['data' => self::VCF, 'calendar' => self::CAL])->status, 'a field of the other import');
    }

    public function testSharedAndDeletedMailboxes(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $secret = $this->key($tenant, [Scope::MAILBOX_IMPORTS_WRITE], 'Importer')['secret'];
        $this->db->execute("UPDATE mailboxes SET kind = 'shared' WHERE public_id = ?", [$mailbox]);
        $r = $this->http('POST', "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/calendars/import", $secret, ['data' => self::ICS]);
        self::assertSame([409, 'shared_mailbox'], [$r->status, $r->data()['code'] ?? null], $r->body);
        $this->db->execute("UPDATE mailboxes SET kind = 'user', deleted_at = '2026-12-01 00:00:00' WHERE public_id = ?", [$mailbox]);
        $r = $this->http('POST', "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/address-books/import", $secret, ['data' => self::VCF]);
        self::assertSame([409, 'mailbox_deleted'], [$r->status, $r->data()['code'] ?? null], $r->body);
        self::assertSame([], $this->mail->calls);
    }

    public function testOverMcp(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $key = $this->key($tenant, [Scope::MAILBOX_IMPORTS_WRITE], 'Agent key');
        $names = array_column($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/list'], $key['actor'])['result']['tools'] ?? [], 'name');
        self::assertContains('calendars_import', $names);
        self::assertContains('address_books_import', $names);
        $this->mail->answer('contacts/import', 200, ['into' => ['id' => self::BOOK, 'created' => false], 'objects' => 1, 'counts' => ['created' => 1], 'problems' => []]);
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'address_books_import', 'arguments' => ['tenant' => $tenant->publicId, 'mailbox' => $mailbox, 'data' => self::VCF]]], $key['actor']);
        $result = json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        self::assertFalse($result['isError'] ?? false, json_encode($result) ?: '');
        self::assertSame(1, $result['structuredContent']['created']);
    }

    private function mailbox(Tenant $tenant): string
    {
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'lists.example', Actor::system());
        $directory->addMailbox($tenant, 'inbox@lists.example', 'mailkern-mailbox-password', Actor::system());
        return (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['inbox@lists.example']);
    }
}
