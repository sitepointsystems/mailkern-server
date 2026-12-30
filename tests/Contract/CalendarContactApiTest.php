<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Role;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;

/**
 * A mailbox's calendars and contacts (M7.7, #462): read from mk-mail (a fake here; its Go side is tested in
 * internal/caldav, internal/carddav, internal/pim and cmd/mk-mail), for owners only (question 757: the mail trace's
 * rule for personal content), the answer to an invitation audited, and every operation an MCP tool.
 */
final class CalendarContactApiTest extends AppTestCase
{
    private const string CAL = '0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d';
    private const string BOOK = '1a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d';
    private const string EVENT = 'cGxhbi5pY3M'; // "plan.ics", base64url
    private const string ETAG = '0123456789abcdef0123456789abcdef';

    private FakeMailboxData $mail;

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeMailboxData();
        $this->services->useMailboxData($this->mail);
    }

    /** @return array<string, mixed> an event as mk-mail answers it */
    private static function event(string $partstat = 'NEEDS-ACTION', string $etag = self::ETAG): array
    {
        return [
            'calendar' => self::CAL, 'event' => self::EVENT, 'uid' => 'plan-uid-1', 'etag' => $etag,
            'summary' => 'Planning', 'description' => "Agenda\nsecond line", 'location' => 'Room 2',
            'start' => 1799312400, 'end' => 1799316000, 'all_day' => false, 'floating' => false, 'timezone' => 'Europe/Copenhagen',
            'recurrence' => 'FREQ=WEEKLY;COUNT=3', 'overrides' => 1, 'status' => 'CONFIRMED', 'role' => 'attendee', 'partstat' => $partstat,
            'organizer' => ['address' => 'boss@example.com', 'name' => 'The Boss', 'self' => false],
            'attendees' => [
                ['address' => 'boss@example.com', 'name' => '', 'partstat' => 'ACCEPTED', 'role' => 'CHAIR'],
                ['address' => 'inbox@lists.example', 'name' => 'Inbox', 'partstat' => $partstat, 'role' => 'REQ-PARTICIPANT', 'self' => true],
            ],
            'more_attendees' => 0, 'unverified' => false, 'modified' => 1796000000,
        ];
    }

    public function testOnlyOwnersAndNamedKeys(): void
    {
        foreach ([Scope::CALENDARS_READ, Scope::CALENDARS_WRITE, Scope::CONTACTS_READ] as $scope) {
            self::assertContains($scope, Role::scopes(Role::OWNER));
            self::assertNotContains($scope, Role::scopes(Role::MEMBER));
            self::assertNotContains($scope, Role::scopes(Role::VIEWER));
            self::assertNotContains($scope, Scope::DEFAULT);
            self::assertArrayHasKey($scope, Scope::LABELS);
        }
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox";
        $this->mail->responder = static fn (string $call): array => match ($call) {
            'calendars/list' => ['status' => 200, 'body' => ['calendars' => []]],
            'contacts/books' => ['status' => 200, 'body' => ['address_books' => []]],
            default => ['status' => 500, 'body' => []],
        };
        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($tenant, $role));
            foreach (['/calendars', '/invitations', '/address-books'] as $p) {
                self::assertSame(403, $this->httpAs($session, 'GET', $base . $p)->status, "$role $p");
            }
        }
        // a key without the scopes, a key of another tenant, a key that reads but may not answer
        $plain = $this->key($tenant, [Scope::MAILBOXES_READ], 'Mailboxes key')['secret'];
        self::assertSame(403, $this->http('GET', "$base/calendars", $plain)->status);
        $other = $this->key($this->tenant('Other'), [Scope::CALENDARS_READ], 'Theirs')['secret'];
        self::assertSame(404, $this->http('GET', "$base/calendars", $other)->status);
        $reader = $this->key($tenant, [Scope::CALENDARS_READ], 'Reader')['secret'];
        self::assertSame(200, $this->http('GET', "$base/calendars", $reader)->status);
        self::assertSame(403, $this->http('GET', "$base/address-books", $reader)->status);
        self::assertSame(403, $this->http('POST', "$base/calendars/" . self::CAL . '/events/' . self::EVENT . '/answer', $reader, ['answer' => 'accepted'])->status);
        $owner = $this->signIn($this->member($tenant, 'owner'));
        self::assertSame(200, $this->httpAs($owner, 'GET', "$base/calendars")->status);
        self::assertSame(200, $this->httpAs($owner, 'GET', "$base/address-books")->status);
        // nobody's call reached mk-mail but the allowed ones
        self::assertSame(['calendars/list', 'calendars/list', 'contacts/books'], array_column($this->mail->calls, 0));
        // a mailbox of another tenant is not found through this one
        self::assertSame(404, $this->http('GET', "/v1/tenants/{$tenant->publicId}/mailboxes/mbx_00000000000000000000000000/calendars", $reader)->status);
    }

    public function testCalendarsAndEvents(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $store = $this->db->row('SELECT t.mail_store_id, m.store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.public_id = ?', [$mailbox]);
        $secret = $this->key($tenant, [Scope::CALENDARS_READ], 'Calendar key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/calendars";

        $this->mail->answer('calendars/list', 200, ['calendars' => [
            ['id' => self::CAL, 'name' => 'calendar', 'display_name' => 'Calendar', 'description' => '', 'color' => '#3366CC', 'components' => ['VEVENT', 'VTODO'], 'objects' => 4, 'created' => 1796000000],
            ['id' => '../not-an-id', 'name' => 'x'],
        ]]);
        $list = $this->http('GET', $base, $secret);
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatchesResponseSchema('calendars.list', 200, $list->data());
        self::assertSame([[self::CAL, 'Calendar', '#3366CC', 4]], array_map(static fn (array $c): array => [$c['id'], $c['display_name'], $c['color'], $c['events']], $list->data()['data']));
        self::assertSame(['calendars/list', ['tenant' => $store['mail_store_id'], 'mailbox' => $store['store_id']]], $this->mail->calls[0]);

        $this->mail->answer('calendars/events', 200, ['truncated' => true, 'instances' => [
            ['event' => self::EVENT, 'uid' => 'plan-uid-1', 'summary' => 'Planning', 'location' => '', 'start' => 1796374800, 'end' => 1796378400, 'all_day' => false, 'floating' => false, 'recurring' => true, 'recurrence_id' => '20261204T090000Z', 'status' => 'CONFIRMED', 'role' => 'attendee', 'partstat' => 'ACCEPTED'],
            ['event' => 'aG9saWRheQ', 'summary' => 'Holiday', 'start' => 1796342400, 'end' => 1796428800, 'all_day' => true, 'floating' => true, 'recurring' => false, 'role' => ''],
            ['event' => 'Zmxvdw', 'summary' => 'Wall clock', 'start' => 1796374800, 'end' => 1796374800, 'all_day' => false, 'floating' => true],
            ['event' => 'not/an id', 'summary' => 'dropped'],
        ]]);
        $events = $this->http('GET', "$base/" . self::CAL . '/events', $secret);
        self::assertSame(200, $events->status, $events->body);
        $this->assertMatchesResponseSchema('calendar_events.list', 200, $events->data());
        $d = $events->data();
        // the default range: today (UTC, by the frozen clock) and 30 days
        self::assertSame(['2026-12-03T00:00:00Z', '2027-01-02T00:00:00Z', true], [$d['from'], $d['to'], $d['truncated']]);
        self::assertSame(['calendars/events', ['tenant' => $store['mail_store_id'], 'mailbox' => $store['store_id'], 'address' => 'inbox@lists.example', 'calendar' => self::CAL, 'from' => 1796256000, 'to' => 1798848000, 'limit' => 200]], $this->mail->calls[1]);
        self::assertSame([
            ['2026-12-04T09:00:00Z', '2026-12-04T10:00:00Z', 'accepted', 'confirmed', 'attendee'],
            ['2026-12-04', '2026-12-05', null, null, null],
            ['2026-12-04T09:00:00', '2026-12-04T09:00:00', null, null, null],
        ], array_map(static fn (array $i): array => [$i['start'], $i['end'], $i['partstat'], $i['status'], $i['role']], $d['data']));

        $this->mail->answer('calendars/events', 200, ['instances' => []]);
        $ranged = $this->http('GET', "$base/" . self::CAL . '/events', $secret, query: ['from' => '2027-01-04T10:00:00+01:00', 'to' => '2027-01-11T00:00:00Z', 'limit' => '5']);
        self::assertSame(200, $ranged->status, $ranged->body);
        self::assertSame([1799053200, 1799625600, 5], [$this->mail->calls[2][1]['from'], $this->mail->calls[2][1]['to'], $this->mail->calls[2][1]['limit']]);
        $calls = count($this->mail->calls);
        foreach ([
            ['from' => 'tomorrow'], ['from' => '2027-01-04T00:00:00Z', 'to' => '2027-01-04T00:00:00Z'],
            ['from' => '2027-01-01T00:00:00Z', 'to' => '2028-01-04T00:00:00Z'], ['limit' => '0'], ['limit' => '1001'],
        ] as $bad) {
            self::assertSame(422, ($r = $this->http('GET', "$base/" . self::CAL . '/events', $secret, query: $bad))->status, json_encode($bad) . $r->body);
        }
        self::assertSame(404, $this->http('GET', "$base/not-a-calendar/events", $secret)->status);
        self::assertSame($calls, count($this->mail->calls), 'a refused query never reaches the mail server');

        // what mk-mail says
        $this->mail->answer('calendars/events', 404, ['error' => 'not_found']);
        self::assertSame(404, $this->http('GET', "$base/" . self::CAL . '/events', $secret)->status);
        $this->mail->answer('calendars/list', 503, ['error' => 'calendars_unavailable']);
        self::assertSame([503, 'calendars_unavailable'], [($r = $this->http('GET', $base, $secret))->status, $r->data()['code'] ?? null]);
        $this->mail->answer('calendars/list', 429, ['error' => 'busy']);
        self::assertSame(429, $this->http('GET', $base, $secret)->status);
        $this->mail->fail = true;
        self::assertSame([503, 'mail_server_unavailable'], [($r = $this->http('GET', $base, $secret))->status, $r->data()['code'] ?? null]);
    }

    public function testAnEventAndItsAnswer(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $secret = $this->key($tenant, [Scope::CALENDARS_READ, Scope::CALENDARS_WRITE], 'Calendar key')['secret'];
        $path = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/calendars/" . self::CAL . '/events/' . self::EVENT;

        $this->mail->answer('calendars/event', 200, self::event());
        $event = $this->http('GET', $path, $secret);
        self::assertSame(200, $event->status, $event->body);
        $this->assertMatchesResponseSchema('calendar_events.get', 200, $event->data());
        $e = $event->data();
        self::assertSame(['Planning', "Agenda\nsecond line", '2027-01-07T09:00:00Z', 'needs_action', self::ETAG, 'The Boss', 'FREQ=WEEKLY;COUNT=3'], [$e['summary'], $e['description'], $e['start'], $e['partstat'], $e['version'], $e['organizer']['name'], $e['recurrence']]);
        self::assertSame([[false, 'accepted', null], [true, 'needs_action', 'Inbox']], array_map(static fn (array $a): array => [$a['self'], $a['partstat'], $a['name']], $e['attendees']));

        $invitations = ['invitations' => [self::event() + ['waiting' => 2]], 'truncated' => false];
        $this->mail->answer('calendars/invitations', 200, $invitations);
        $inv = $this->http('GET', "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/invitations", $secret);
        self::assertSame(200, $inv->status, $inv->body);
        $this->assertMatchesResponseSchema('calendar_invitations.list', 200, $inv->data());
        self::assertSame([2, self::EVENT], [$inv->data()['data'][0]['waiting'], $inv->data()['data'][0]['event']['id']]);

        // refused before mk-mail is asked
        $calls = count($this->mail->calls);
        foreach ([['answer' => 'maybe'], ['answer' => 'accepted', 'note' => 'x'], ['answer' => 'accepted', 'version' => 'NOT-HEX'], []] as $bad) {
            self::assertSame(422, ($r = $this->http('POST', "$path/answer", $secret, $bad))->status, json_encode($bad) . $r->body);
        }
        self::assertSame($calls, count($this->mail->calls));

        $this->mail->answer('calendars/answer', 200, ['event' => self::event('TENTATIVE', 'fedcba9876543210'), 'replied_to' => 'boss@example.com']);
        $answered = $this->http('POST', "$path/answer", $secret, ['answer' => 'tentative', 'version' => self::ETAG]);
        self::assertSame(200, $answered->status, $answered->body);
        $this->assertMatchesResponseSchema('calendar_events.answer', 200, $answered->data());
        self::assertSame(['tentative', 'fedcba9876543210', 'boss@example.com'], [$answered->data()['event']['partstat'], $answered->data()['event']['version'], $answered->data()['replied_to']]);
        $sent = end($this->mail->calls);
        self::assertSame(['calendars/answer', 'TENTATIVE', self::ETAG, 'inbox@lists.example', self::EVENT], [$sent[0], $sent[1]['answer'], $sent[1]['etag'], $sent[1]['address'], $sent[1]['event']]);
        // in the audit log: who, which mailbox, the event's UID and the answer; never its title or text
        $audit = $this->db->row("SELECT target_type, target_public_id, detail FROM audit_events WHERE tenant_id = ? AND action = 'calendar_invitation.answered'", [$tenant->id]);
        self::assertNotNull($audit);
        self::assertSame(['mailbox', $mailbox], [$audit['target_type'], $audit['target_public_id']]);
        $detail = json_decode((string) $audit['detail'], true);
        self::assertSame(['plan-uid-1', 'tentative', 'boss@example.com', self::CAL], [$detail['event_uid'], $detail['answer'], $detail['replied_to'], $detail['calendar_id']]);
        self::assertStringNotContainsString('Planning', (string) $audit['detail']);
        self::assertStringNotContainsString('Agenda', (string) $audit['detail']);

        // what mk-mail refuses; none of it is audited
        foreach ([[409, 'changed', 409, 'changed'], [409, 'not_invited', 409, 'not_invited'], [409, 'refused', 409, 'refused'], [404, 'not_found', 404, 'not_found'], [500, 'store_error', 503, 'mail_server_error']] as [$status, $code, $want, $wantCode]) {
            $this->mail->answer('calendars/answer', $status, ['error' => $code]);
            $r = $this->http('POST', "$path/answer", $secret, ['answer' => 'declined']);
            self::assertSame([$want, $wantCode], [$r->status, $r->data()['code'] ?? null], $r->body);
        }
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'calendar_invitation.answered'"));

        // not for a deleted mailbox
        $this->services->mailboxService()->delete(Actor::system(), $tenant->publicId, $mailbox);
        $calls = count($this->mail->calls);
        self::assertSame([409, 'mailbox_deleted'], [($r = $this->http('POST', "$path/answer", $secret, ['answer' => 'accepted']))->status, $r->data()['code'] ?? null]);
        self::assertSame($calls, count($this->mail->calls));
    }

    public function testContacts(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $secret = $this->key($tenant, [Scope::CONTACTS_READ], 'Contacts key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/address-books";

        $this->mail->answer('contacts/books', 200, ['address_books' => [['id' => self::BOOK, 'name' => 'contacts', 'display_name' => 'Contacts', 'description' => '', 'contacts' => 120, 'created' => 1796000000]]]);
        $books = $this->http('GET', $base, $secret);
        self::assertSame(200, $books->status, $books->body);
        $this->assertMatchesResponseSchema('address_books.list', 200, $books->data());
        self::assertSame(120, $books->data()['data'][0]['contacts']);

        $this->mail->answer('contacts/list', 200, ['total' => 120, 'next' => 50, 'truncated' => false, 'contacts' => [
            ['contact' => 'YWxwaGEudmNm', 'uid' => 'alpha', 'name' => 'Alpha Example', 'organization' => 'Example Ltd', 'emails' => ['alpha@example.com'], 'phones' => ['+45 1234'], 'kind' => 'individual', 'photo_version' => self::ETAG, 'modified' => 1796000000],
            ['contact' => 'YnJhdm8udmNm', 'uid' => 'bravo', 'name' => 'Bravo Example', 'photo_version' => '', 'modified' => 1796000000],
        ]]);
        $list = $this->http('GET', "$base/" . self::BOOK . '/contacts', $secret, query: ['q' => ' alpha ']);
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatchesResponseSchema('contacts.list', 200, $list->data());
        self::assertSame([self::ETAG, null], array_column($list->data()['data'], 'photo_version'));
        self::assertSame(['o50', 120, 'Alpha Example'], [$list->data()['next_cursor'], $list->data()['total'], $list->data()['data'][0]['name']]);
        self::assertSame(['address_book' => self::BOOK, 'query' => 'alpha', 'offset' => 0, 'limit' => 50], array_diff_key(end($this->mail->calls)[1], ['tenant' => 1, 'mailbox' => 1]));

        $this->mail->answer('contacts/list', 200, ['total' => 120, 'next' => -1, 'contacts' => []]);
        $page = $this->http('GET', "$base/" . self::BOOK . '/contacts', $secret, query: ['cursor' => 'o50', 'limit' => '100']);
        self::assertSame([200, null], [$page->status, $page->data()['next_cursor']], $page->body);
        self::assertSame([50, 100], [end($this->mail->calls)[1]['offset'], end($this->mail->calls)[1]['limit']]);
        foreach ([['cursor' => '50'], ['limit' => '201'], ['q' => str_repeat('x', 201)]] as $bad) {
            self::assertSame(422, $this->http('GET', "$base/" . self::BOOK . '/contacts', $secret, query: $bad)->status, json_encode($bad));
        }

        $this->mail->answer('contacts/get', 200, [
            'contact' => 'YWxwaGEudmNm', 'uid' => 'alpha', 'etag' => self::ETAG, 'version' => '4.0', 'kind' => 'individual', 'name' => 'Alpha Example',
            'family_name' => 'Example', 'given_name' => 'Alpha', 'nickname' => '', 'organization' => 'Example Ltd', 'title' => 'Engineer',
            'birthday' => '--0412', 'note' => 'Met at a conference', 'emails' => [['value' => 'alpha@example.com', 'types' => ['work']]],
            'phones' => [['value' => '+45 1234', 'types' => ['cell']]], 'addresses' => [['value' => "Street 1\n1000 Town", 'types' => ['home']]],
            'urls' => [], 'categories' => ['friends'], 'has_photo' => true, 'photo_version' => self::ETAG, 'modified' => 1796000000,
        ]);
        $contact = $this->http('GET', "$base/" . self::BOOK . '/contacts/YWxwaGEudmNm', $secret);
        self::assertSame(200, $contact->status, $contact->body);
        $this->assertMatchesResponseSchema('contacts.get', 200, $contact->data());
        self::assertSame(self::ETAG, $contact->data()['photo_version']);
        self::assertSame(['Alpha', null, '--0412', true, ['work']], [$contact->data()['given_name'], $contact->data()['nickname'], $contact->data()['birthday'], $contact->data()['has_photo'], $contact->data()['emails'][0]['types']]);
        $this->mail->answer('contacts/get', 404, ['error' => 'not_found']);
        self::assertSame(404, $this->http('GET', "$base/" . self::BOOK . '/contacts/bm9uZQ', $secret)->status);
        $this->mail->answer('contacts/books', 503, ['error' => 'contacts_unavailable']);
        self::assertSame([503, 'contacts_unavailable'], [($r = $this->http('GET', $base, $secret))->status, $r->data()['code'] ?? null]);
    }

    public function testAContactWithoutAPhotoSaysSo(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $secret = $this->key($tenant, [Scope::CONTACTS_READ], 'Contacts key')['secret'];
        $path = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/address-books/" . self::BOOK . '/contacts/YWxwaGEudmNm';
        $this->mail->answer('contacts/get', 200, ['contact' => 'YWxwaGEudmNm', 'uid' => 'alpha', 'name' => 'Alpha', 'has_photo' => false, 'photo_version' => '', 'modified' => 1796000000]);
        $contact = $this->http('GET', $path, $secret);
        $this->assertMatchesResponseSchema('contacts.get', 200, $contact->data());
        self::assertSame([false, null], [$contact->data()['has_photo'], $contact->data()['photo_version']]);
        $this->mail->answer('contacts/photo', 404, ['error' => 'not_found']);
        $none = $this->http('GET', "$path/photo", $secret);
        self::assertSame([404, 'not_found'], [$none->status, $none->data()['code'] ?? null], $none->body);
        $this->assertMatchesResponseSchema('contacts.photo', 404, $none->data());
    }

    public function testAContactsPhoto(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $store = $this->db->row('SELECT t.mail_store_id, m.store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.public_id = ?', [$mailbox]);
        $secret = $this->key($tenant, [Scope::CONTACTS_READ], 'Contacts key')['secret'];
        $path = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/address-books/" . self::BOOK . '/contacts/YWxwaGEudmNm/photo';
        foreach (['image/jpeg' => "\xff\xd8\xff\xe0 jpeg", 'image/png' => "\x89PNG\r\n\x1a\n", 'image/webp' => "RIFF\x04\x00\x00\x00WEBPVP8 ", 'image/gif' => 'GIF89a'] as $type => $bytes) {
            $this->mail->answer('contacts/photo', 200, ['content_type' => $type, 'data' => base64_encode($bytes), 'version' => self::ETAG]);
            $photo = $this->http('GET', $path, $secret)->drain();
            self::assertSame([200, $bytes], [$photo->status, $photo->body]);
            self::assertSame(
                [$type, '"' . self::ETAG . '"', 'no-store', 'nosniff', "default-src 'none'; sandbox"],
                array_map(static fn (string $h): ?string => $photo->headers[$h] ?? null, ['Content-Type', 'ETag', 'Cache-Control', 'X-Content-Type-Options', 'Content-Security-Policy']),
            );
        }
        self::assertSame(['contacts/photo', ['tenant' => $store['mail_store_id'], 'mailbox' => $store['store_id'], 'address_book' => self::BOOK, 'contact' => 'YWxwaGEudmNm']], end($this->mail->calls));

        // what the mail server must not say is never passed on: another type, no base64, no version
        foreach ([['content_type' => 'text/html'], ['content_type' => 'image/svg+xml'], ['data' => '%%'], ['data' => ''], ['version' => "x\r\nSet-Cookie: a=b"]] as $bad) {
            $this->mail->answer('contacts/photo', 200, $bad + ['content_type' => 'image/gif', 'data' => base64_encode('GIF89a'), 'version' => self::ETAG]);
            $r = $this->http('GET', $path, $secret);
            self::assertSame([503, 'mail_server_error'], [$r->status, $r->stream === null ? $r->data()['code'] : 'streamed'], json_encode($bad) ?: '');
        }
        $this->mail->answer('contacts/photo', 500, ['error' => 'store_error', 'path' => '/var/lib/secret']);
        $r = $this->http('GET', $path, $secret);
        self::assertSame(503, $r->status);
        self::assertStringNotContainsString('/var/lib', $r->body);
        $this->mail->answer('contacts/photo', 503, ['error' => 'contacts_unavailable']);
        self::assertSame('contacts_unavailable', $this->http('GET', $path, $secret)->data()['code']);
    }

    public function testAContactsPhotoIsRefusedWithoutTheRight(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $other = $this->tenant('Other');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($other, 'other.example', Actor::system());
        $directory->addMailbox($other, 'theirs@other.example', 'mailkern-mailbox-password', Actor::system());
        $theirs = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['theirs@other.example']);
        $this->mail->responder = static fn (): array => ['status' => 200, 'body' => ['content_type' => 'image/gif', 'data' => base64_encode('GIF89a'), 'version' => self::ETAG]];
        $at = static fn (string $t, string $m, string $book = self::BOOK, string $contact = 'YWxwaGEudmNm'): string => "/v1/tenants/$t/mailboxes/$m/address-books/$book/contacts/$contact/photo";
        $key = $this->key($tenant, [Scope::CONTACTS_READ], 'Contacts key')['secret'];
        $otherScopes = $this->key($tenant, [Scope::MAILBOXES_READ, Scope::CALENDARS_READ], 'Another key')['secret'];

        self::assertSame(401, $this->http('GET', $at($tenant->publicId, $mailbox))->status, 'no key');
        self::assertSame([403, 'missing_scope'], [($r = $this->http('GET', $at($tenant->publicId, $mailbox), $otherScopes))->status, $r->data()['code'] ?? null]);
        foreach (['member', 'viewer'] as $role) {
            self::assertSame(403, $this->httpAs($this->signIn($this->member($tenant, $role)), 'GET', $at($tenant->publicId, $mailbox))->status, $role);
        }
        self::assertSame(404, $this->http('GET', $at($other->publicId, $theirs), $key)->status, 'another tenant');
        $foreign = $this->http('GET', $at($tenant->publicId, $theirs), $key);
        $missing = $this->http('GET', $at($tenant->publicId, 'mbx_00000000000000000000000000'), $key);
        self::assertSame([404, 404], [$foreign->status, $missing->status], 'another tenant\'s mailbox');
        self::assertSame($missing->data()['detail'] ?? null, $foreign->data()['detail'] ?? null, 'not yours reads as missing');
        self::assertSame(404, $this->http('GET', $at($tenant->publicId, $mailbox, 'not-a-book'), $key)->status);
        self::assertSame(404, $this->http('GET', $at($tenant->publicId, $mailbox, self::BOOK, 'a.b'), $key)->status);
        self::assertSame([], $this->mail->calls, 'no refused call reaches the mail server');
        self::assertSame(200, $this->http('GET', $at($tenant->publicId, $mailbox), $key)->status);
    }

    public function testWithoutTheMailServersAddress(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $owner = $this->actorFor($this->member($tenant, 'owner'));
        $service = new \Mailkern\MailServer\CalendarService(new \Mailkern\MailServer\MailboxDataAccess($this->db, $this->services->tenantRepository(), null), $this->services->audit(), $this->clock);
        try {
            $service->calendars($owner, $tenant->publicId, $mailbox);
            self::fail('answered without the mail server');
        } catch (\Mailkern\Kernel\Failure $f) {
            self::assertSame([503, 'mail_server_unavailable'], [$f->status, $f->errorCode]);
        }
    }

    public function testOverMcp(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant);
        $key = $this->key($tenant, [Scope::CALENDARS_READ, Scope::CALENDARS_WRITE, Scope::CONTACTS_READ], 'Agent key');
        $names = array_column($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/list'], $key['actor'])['result']['tools'] ?? [], 'name');
        foreach (['calendars_list', 'calendar_events_list', 'calendar_events_get', 'calendar_events_answer', 'calendar_invitations_list', 'address_books_list', 'contacts_list', 'contacts_get'] as $tool) {
            self::assertContains($tool, $names);
        }
        $call = function (string $name, array $arguments) use ($key): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $arguments]], $key['actor']);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        };
        $this->mail->answer('calendars/answer', 200, ['event' => self::event('ACCEPTED', 'fedcba9876543210'), 'replied_to' => 'boss@example.com']);
        $done = $call('calendar_events_answer', ['tenant' => $tenant->publicId, 'mailbox' => $mailbox, 'calendar' => self::CAL, 'event' => self::EVENT, 'answer' => 'accepted']);
        self::assertFalse($done['isError'] ?? false, json_encode($done) ?: '');
        self::assertSame('accepted', $done['structuredContent']['event']['partstat']);
        $this->mail->answer('contacts/list', 200, ['total' => 0, 'next' => -1, 'contacts' => []]);
        $list = $call('contacts_list', ['tenant' => $tenant->publicId, 'mailbox' => $mailbox, 'book' => self::BOOK, 'q' => 'alpha']);
        self::assertFalse($list['isError'] ?? false, json_encode($list) ?: '');
        self::assertSame(0, $list['structuredContent']['total']);
    }

    private function mailbox(Tenant $tenant): string
    {
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'lists.example', Actor::system());
        $directory->addMailbox($tenant, 'inbox@lists.example', 'mailkern-mailbox-password', Actor::system());
        return (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['inbox@lists.example']);
    }
}
