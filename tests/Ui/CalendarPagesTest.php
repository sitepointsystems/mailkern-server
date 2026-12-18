<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;

/**
 * A mailbox's Calendar and Contacts screens (M7.7, #462): the invitations with Accept, Maybe and Decline, a week of
 * events, an event's page, the contacts searched and paged, a contact's page (mk-mail is a fake here). Owners only:
 * a member sees no link and is told who may look, and mk-mail is never asked for them.
 */
final class CalendarPagesTest extends AppTestCase
{
    private const string CAL = '0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d';
    private const string BOOK = '1a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d';
    private const string EVENT = 'cGxhbi5pY3M';
    private const string ETAG = '0123456789abcdef0123456789abcdef';

    private FakeMailboxData $mail;

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeMailboxData();
        $this->services->useMailboxData($this->mail);
    }

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    /** @return array{0: Tenant, 1: string} the tenant and its mailbox's public id */
    private function seed(): array
    {
        $tenant = $this->tenant('Acme');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'lists.example', Actor::system());
        $directory->addMailbox($tenant, 'inbox@lists.example', 'mailkern-mailbox-password', Actor::system());
        return [$tenant, (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['inbox@lists.example'])];
    }

    /** @return array<string, mixed> an event as mk-mail answers it */
    private static function event(string $partstat = 'NEEDS-ACTION', string $etag = self::ETAG): array
    {
        return [
            'calendar' => self::CAL, 'event' => self::EVENT, 'uid' => 'plan-uid-1', 'etag' => $etag,
            'summary' => '<script>alert(1)</script> Planning', 'description' => "Agenda\nsecond line", 'location' => 'Room 2',
            'start' => 1799312400, 'end' => 1799316000, 'all_day' => false, 'floating' => false, 'timezone' => 'Europe/Copenhagen',
            'status' => 'CONFIRMED', 'role' => 'attendee', 'partstat' => $partstat,
            'organizer' => ['address' => 'boss@example.com', 'name' => 'The Boss', 'self' => false],
            'attendees' => [
                ['address' => 'boss@example.com', 'name' => '', 'partstat' => 'ACCEPTED', 'role' => 'CHAIR'],
                ['address' => 'inbox@lists.example', 'name' => 'Inbox', 'partstat' => $partstat, 'role' => 'REQ-PARTICIPANT', 'self' => true],
            ],
            'more_attendees' => 0, 'unverified' => true, 'modified' => 1796000000,
        ];
    }

    public function testAnOwnersCalendarAndAnswer(): void
    {
        [$tenant, $mailbox] = $this->seed();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/mailboxes/$mailbox";

        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(["$at/calendar"], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//a[@data-calendar-link]/@href') ?: [])));
        self::assertSame(["$at/contacts"], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//a[@data-contacts-link]/@href') ?: [])));

        $this->mail->answer('calendars/list', 200, ['calendars' => [
            ['id' => self::CAL, 'name' => 'calendar', 'display_name' => 'Work', 'components' => ['VEVENT'], 'objects' => 1],
            ['id' => '2a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d', 'name' => 'tasks', 'display_name' => 'Tasks', 'components' => ['VTODO'], 'objects' => 0],
        ]]);
        $this->mail->answer('calendars/events', 200, ['instances' => [
            ['event' => self::EVENT, 'summary' => 'Planning', 'location' => 'Room 2', 'start' => 1799312400, 'end' => 1799316000, 'all_day' => false, 'floating' => false, 'recurring' => true, 'role' => 'attendee', 'partstat' => 'NEEDS-ACTION', 'status' => 'CONFIRMED'],
            ['event' => 'aG9saWRheQ', 'summary' => 'Holiday', 'start' => 1799020800, 'end' => 1799107200, 'all_day' => true, 'floating' => true, 'recurring' => false],
        ]]);
        $this->mail->answer('calendars/invitations', 200, ['invitations' => [self::event() + ['waiting' => 1]], 'truncated' => false]);
        $calendar = $this->dom($this->browser($owner, 'GET', "$at/calendar", query: ['from' => '2027-01-04']));
        self::assertSame(['Work'], $this->texts($calendar, '//*[@data-calendar-name]'), 'the tasks list is not a calendar of events');
        self::assertSame(['Mon 4 Jan 2027 to Sun 10 Jan 2027'], $this->texts($calendar, '//*[@data-range]'));
        self::assertSame(['2027-01-04', '2027-01-07'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($calendar->query('//*[@data-day]/@data-day') ?: [])));
        self::assertStringContainsString('Mon 4 Jan 2027, all day', implode(' ', $this->texts($calendar, '//*[@data-instance="aG9saWRheQ"]')));
        self::assertStringContainsString('Thu 7 Jan 2027, 09:00–10:00 UTC', implode(' ', $this->texts($calendar, '//*[@data-instance="' . self::EVENT . '"]')));
        self::assertSame([1799020800, 1799625600, 1000], [$this->mail->calls[1][1]['from'], $this->mail->calls[1][1]['to'], $this->mail->calls[1][1]['limit']]);
        // the invitation, its title as text, its three answers with the version read
        $invitation = '//*[@data-invitation="' . self::EVENT . '"]';
        self::assertStringContainsString('<script>alert(1)</script> Planning', implode(' ', $this->texts($calendar, $invitation)));
        self::assertSame(0, $calendar->query('//script[contains(., "alert(1)")]')->length);
        self::assertSame(['accepted', 'tentative', 'declined'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($calendar->query("$invitation//form/@data-answer") ?: [])));
        self::assertSame(self::ETAG, $calendar->query("$invitation//form[@data-answer=\"accepted\"]//input[@name=\"version\"]/@value")->item(0)?->nodeValue);
        self::assertSame(1, $calendar->query("$invitation//*[@data-badge]")->length, 'the unverified organizer is marked');

        // Maybe, from the calendar page
        $this->mail->answer('calendars/answer', 200, ['event' => self::event('TENTATIVE', 'fedcba9876543210'), 'replied_to' => 'boss@example.com']);
        $answered = $this->browser($owner, 'POST', "$at/calendar/" . self::CAL . '/' . self::EVENT . '/answer', ['answer' => 'tentative', 'version' => self::ETAG, 'back' => 'calendar']);
        self::assertSame([303, "$at/calendar"], [$answered->status, $answered->headers['Location'] ?? null]);
        $sent = end($this->mail->calls);
        self::assertSame(['calendars/answer', 'TENTATIVE', self::ETAG], [$sent[0], $sent[1]['answer'], $sent[1]['etag']]);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'calendar_invitation.answered'"));
        $this->mail->responder = static fn (string $call): array => ['status' => 200, 'body' => $call === 'calendars/list' ? ['calendars' => []] : ['invitations' => []]];
        self::assertStringContainsString('Answered maybe. The organizer, boss@example.com, gets the answer.', implode(' ', $this->texts($this->dom($this->browser($owner, 'GET', "$at/calendar")), '//*[@data-toast]')));

        // the event changed since: said, from the event's page, and nothing audited
        $this->mail->answer('calendars/answer', 409, ['error' => 'changed']);
        $again = $this->browser($owner, 'POST', "$at/calendar/" . self::CAL . '/' . self::EVENT . '/answer', ['answer' => 'declined', 'version' => self::ETAG, 'back' => 'event']);
        self::assertSame("$at/calendar/" . self::CAL . '/' . self::EVENT, $again->headers['Location'] ?? null);
        $this->mail->answer('calendars/event', 200, self::event('TENTATIVE', 'fedcba9876543210'));
        $event = $this->dom($this->browser($owner, 'GET', "$at/calendar/" . self::CAL . '/' . self::EVENT));
        self::assertStringContainsString('changed since this page showed it', implode(' ', $this->texts($event, '//*[@data-toast]')));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'calendar_invitation.answered'"));
        // the event's page: what, when, who; the answer forms with the new version
        self::assertSame(['<script>alert(1)</script> Planning'], $this->texts($event, '//*[@data-summary]'));
        self::assertSame(['Thu 7 Jan 2027, 09:00–10:00 UTC'], $this->texts($event, '//*[@data-when]'));
        self::assertSame(['The Boss <boss@example.com>'], $this->texts($event, '//*[@data-organizer]'));
        self::assertSame(['boss@example.com', 'inbox@lists.example'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($event->query('//tr/@data-attendee') ?: [])));
        self::assertSame(1, $event->query('//*[@data-unverified]')->length);
        self::assertSame('fedcba9876543210', $event->query('//form[@data-answer="declined"]//input[@name="version"]/@value')->item(0)?->nodeValue);
        self::assertSame(['Agenda second line'], $this->texts($event, '//*[@data-description]'));

        // a choice that is not one is never sent
        $calls = count($this->mail->calls);
        $this->browser($owner, 'POST', "$at/calendar/" . self::CAL . '/' . self::EVENT . '/answer', ['answer' => 'maybe']);
        self::assertSame($calls, count($this->mail->calls));
    }

    public function testMembersAreToldWhoMayLook(): void
    {
        [$tenant, $mailbox] = $this->seed();
        $member = $this->signIn($this->member($tenant, 'member', 'member@example.com'));
        $at = "/tenants/{$tenant->publicId}/mailboxes/$mailbox";
        $page = $this->dom($this->browser($member, 'GET', $at));
        self::assertSame(0, $page->query('//*[@data-pim-links]')->length);
        foreach (["$at/calendar", "$at/contacts", "$at/calendar/" . self::CAL . '/' . self::EVENT, "$at/contacts/" . self::BOOK . '/YWxwaGEudmNm'] as $path) {
            $r = $this->browser($member, 'GET', $path);
            self::assertSame(403, $r->status, $path);
            self::assertStringContainsString('for the tenant&#039;s owners', $r->body, $path);
        }
        $r = $this->browser($member, 'POST', "$at/calendar/" . self::CAL . '/' . self::EVENT . '/answer', ['answer' => 'accepted']);
        self::assertSame(303, $r->status);
        self::assertSame([], $this->mail->calls, 'mk-mail is never asked');
    }

    public function testTheMailServerWithoutCalendars(): void
    {
        [$tenant, $mailbox] = $this->seed();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/mailboxes/$mailbox";
        $this->mail->answer('calendars/list', 503, ['error' => 'calendars_unavailable']);
        $r = $this->browser($owner, 'GET', "$at/calendar");
        self::assertSame(200, $r->status);
        self::assertStringContainsString('CalDAV listener is off', implode(' ', $this->texts($this->dom($r), '//*[@data-problem]')));
        $this->mail->fail = true;
        self::assertStringContainsString('cannot be reached', implode(' ', $this->texts($this->dom($this->browser($owner, 'GET', "$at/contacts")), '//*[@data-problem]')));
    }

    public function testContacts(): void
    {
        [$tenant, $mailbox] = $this->seed();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/mailboxes/$mailbox";
        $books = ['address_books' => [['id' => self::BOOK, 'name' => 'contacts', 'display_name' => 'Friends', 'contacts' => 120]]];

        $this->mail->answer('contacts/books', 200, $books);
        $this->mail->answer('contacts/list', 200, ['total' => 120, 'next' => 50, 'contacts' => [
            ['contact' => 'YWxwaGEudmNm', 'name' => 'Alpha Example', 'organization' => 'Example Ltd', 'emails' => ['alpha@example.com'], 'phones' => ['+45 1234']],
        ]]);
        $list = $this->dom($this->browser($owner, 'GET', "$at/contacts", query: ['q' => ' alpha ']));
        self::assertSame(['Friends'], $this->texts($list, '//*[@data-book-name]'));
        self::assertSame(['alpha', 0, 50], [end($this->mail->calls)[1]['query'], end($this->mail->calls)[1]['offset'], end($this->mail->calls)[1]['limit']]);
        self::assertSame("$at/contacts/" . self::BOOK . '/YWxwaGEudmNm', $list->query('//tr[@data-contact="YWxwaGEudmNm"]//a/@href')->item(0)?->nodeValue);
        $next = (string) $list->query('//a[@data-next]/@href')->item(0)?->nodeValue;
        self::assertSame("$at/contacts?" . http_build_query(['book' => self::BOOK, 'q' => 'alpha', 'cursor' => 'o50']), $next);

        $this->mail->answer('contacts/books', 200, $books);
        $this->mail->answer('contacts/list', 200, ['total' => 120, 'next' => -1, 'contacts' => []]);
        $second = $this->dom($this->browser($owner, 'GET', "$at/contacts", query: ['book' => self::BOOK, 'q' => 'alpha', 'cursor' => 'o50']));
        self::assertSame(50, end($this->mail->calls)[1]['offset']);
        self::assertSame([0, 1], [$second->query('//a[@data-next]')->length, $second->query('//a[@data-first]')->length]);

        $this->mail->answer('contacts/get', 200, [
            'contact' => 'YWxwaGEudmNm', 'uid' => 'alpha', 'etag' => self::ETAG, 'version' => '4.0', 'kind' => 'individual', 'name' => 'Alpha Example',
            'organization' => 'Example Ltd', 'title' => 'Engineer', 'note' => 'Met at a conference',
            'emails' => [['value' => 'alpha@example.com', 'types' => ['WORK']]], 'phones' => [['value' => '+45 1234', 'types' => ['cell']]],
            'urls' => [['value' => 'javascript:alert(1)', 'types' => []]], 'modified' => 1796000000,
        ]);
        $contact = $this->dom($this->browser($owner, 'GET', "$at/contacts/" . self::BOOK . '/YWxwaGEudmNm'));
        self::assertSame(['Alpha Example'], $this->texts($contact, '//*[@data-name]'));
        self::assertSame(['Engineer, Example Ltd'], $this->texts($contact, '//*[@data-organization]'));
        self::assertSame(['alpha@example.com work'], $this->texts($contact, '//*[@data-emails]'));
        self::assertSame(0, $contact->query('//*[@data-urls]//a')->length, 'a web address is text, never a link');
        $this->mail->answer('contacts/get', 404, ['error' => 'not_found']);
        self::assertSame(404, $this->browser($owner, 'GET', "$at/contacts/" . self::BOOK . '/bm9uZQ')->status);
    }

    /** The mailbox's notes (#741): linked from its page for owners, listed and paged, one as plain text. */
    public function testNotes(): void
    {
        [$tenant, $mailbox] = $this->seed();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/mailboxes/$mailbox";
        $note = 'n0123456789abcdef01234567';

        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(["$at/notes"], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//a[@data-notes-link]/@href') ?: [])));

        $this->mail->answer('notes/list', 200, ['total' => 120, 'next' => 50, 'notes' => [
            ['note' => $note, 'uid' => 'W-1', 'folder' => 'Notes/Work', 'title' => '<b>Plan</b>', 'created' => 1796000000, 'modified' => 1796003600, 'size' => 512],
        ]]);
        $list = $this->dom($this->browser($owner, 'GET', "$at/notes", query: ['q' => ' plan ']));
        self::assertSame(['plan', 0, 50], [end($this->mail->calls)[1]['query'], end($this->mail->calls)[1]['offset'], end($this->mail->calls)[1]['limit']]);
        self::assertSame("$at/notes/$note", $list->query("//tr[@data-note=\"$note\"]//a/@href")->item(0)?->nodeValue);
        self::assertSame(['<b>Plan</b>'], $this->texts($list, "//tr[@data-note=\"$note\"]//a"), 'a title is text, never markup');
        self::assertSame(0, $list->query('//tr//b')->length);
        self::assertSame("$at/notes?" . http_build_query(['q' => 'plan', 'cursor' => 'o50']), (string) $list->query('//a[@data-next]/@href')->item(0)?->nodeValue);

        $this->mail->answer('notes/list', 200, ['total' => 0, 'next' => -1, 'notes' => []]);
        $empty = $this->dom($this->browser($owner, 'GET', "$at/notes"));
        self::assertSame(1, $empty->query('//*[@data-no-notes]')->length);

        $this->mail->answer('notes/get', 200, [
            'note' => $note, 'uid' => 'W-1', 'folder' => 'Notes/Work', 'title' => 'Plan', 'created' => 1796000000, 'modified' => 1796003600, 'size' => 512,
            'text' => "Plan\n<script>alert(1)</script> step one", 'truncated' => true, 'attachments' => [['name' => 'sketch.png', 'type' => 'image/png', 'size' => 2048]],
        ]);
        $one = $this->dom($this->browser($owner, 'GET', "$at/notes/$note"));
        self::assertSame(['Plan'], $this->texts($one, '//*[@data-title]'));
        self::assertSame(['Notes/Work'], $this->texts($one, '//*[@data-folder]'));
        self::assertStringContainsString('<script>alert(1)</script> step one', implode(' ', $this->texts($one, '//*[@data-text]')));
        self::assertSame(0, $one->query('//*[@data-text]//script')->length, 'the text is never markup');
        self::assertSame(1, $one->query('//*[@data-truncated]')->length);
        self::assertStringContainsString('sketch.png', implode(' ', $this->texts($one, '//*[@data-attachments]')));
        $this->mail->answer('notes/get', 404, ['error' => 'not_found']);
        self::assertSame(404, $this->browser($owner, 'GET', "$at/notes/$note")->status);
        $this->mail->answer('notes/list', 503, ['error' => 'notes_unavailable']);
        self::assertStringContainsString('cannot read its mail store', implode(' ', $this->texts($this->dom($this->browser($owner, 'GET', "$at/notes")), '//*[@data-problem]')));
    }

    public function testMembersSeeNoNotes(): void
    {
        [$tenant, $mailbox] = $this->seed();
        $member = $this->signIn($this->member($tenant, 'member', 'member@example.com'));
        $at = "/tenants/{$tenant->publicId}/mailboxes/$mailbox";
        self::assertSame(0, $this->dom($this->browser($member, 'GET', $at))->query('//a[@data-notes-link]')->length);
        foreach (["$at/notes", "$at/notes/n0123456789abcdef01234567"] as $path) {
            $r = $this->browser($member, 'GET', $path);
            self::assertSame(403, $r->status, $path);
            self::assertStringContainsString('notes are for the tenant&#039;s owners', $r->body, $path);
        }
        self::assertSame([], $this->mail->calls, 'mk-mail is never asked');
    }

    /** A calendar or contacts file uploaded on the page (M8.6, #471): the owners' form, the call, what became of it. */
    public function testImportAFile(): void
    {
        [$tenant, $mailbox] = $this->seed();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/mailboxes/$mailbox";
        $this->mail->answer('calendars/list', 200, ['calendars' => [['id' => self::CAL, 'name' => 'calendar', 'display_name' => 'Work', 'components' => ['VEVENT'], 'objects' => 1]]]);
        $this->mail->responder = static fn (string $call): array => ['status' => 200, 'body' => ['instances' => [], 'invitations' => []]];
        $page = $this->dom($this->browser($owner, 'GET', "$at/calendar"));
        self::assertSame("$at/calendar/import", $page->query('//form[@data-import-form]/@action')->item(0)?->nodeValue);
        self::assertSame('multipart/form-data', $page->query('//form[@data-import-form]/@enctype')->item(0)?->nodeValue);
        self::assertSame([self::CAL, 'new'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//form[@data-import-form]//select[@name="into"]/option/@value') ?: [])));

        $ics = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\nEND:VCALENDAR\r\n";
        $this->mail->answer('calendars/import', 200, ['into' => ['id' => self::CAL, 'created' => false], 'objects' => 5, 'counts' => ['created' => 3, 'existing' => 1, 'unsupported' => 1], 'problems' => []]);
        $r = $this->upload($owner, "$at/calendar/import", $ics, ['into' => self::CAL, 'replace' => '1']);
        self::assertSame([303, "$at/calendar?cal=" . self::CAL], [$r->status, $r->headers['Location'] ?? null]);
        $sent = end($this->mail->calls);
        self::assertSame(['calendars/import', base64_encode($ics), self::CAL, true], [$sent[0], $sent[1]['data'], $sent[1]['into'], $sent[1]['replace']]);
        $this->mail->responder = static fn (string $call): array => ['status' => 200, 'body' => ['calendars' => [], 'instances' => [], 'invitations' => []]];
        $toast = implode(' ', $this->texts($this->dom($this->browser($owner, 'GET', "$at/calendar")), '//*[@data-toast]'));
        self::assertStringContainsString('The file holds 5 events: 3 added, 1 already there, left as they were.', $toast);
        self::assertStringContainsString('Not imported: 1 of a kind a calendar does not keep', $toast);

        // a new address book, named; a file too large never reaches mk-mail; a broken file is said
        $this->mail->answer('contacts/import', 200, ['into' => ['id' => self::BOOK, 'display_name' => 'Old phone', 'created' => true], 'objects' => 2, 'counts' => ['created' => 2], 'problems' => []]);
        $r = $this->upload($owner, "$at/contacts/import", "BEGIN:VCARD\r\nEND:VCARD\r\n", ['into' => 'new', 'name' => 'Old phone']);
        self::assertSame("$at/contacts?book=" . self::BOOK, $r->headers['Location'] ?? null);
        self::assertSame([true, 'Old phone', false], [end($this->mail->calls)[1]['new'], end($this->mail->calls)[1]['name'], end($this->mail->calls)[1]['replace']]);
        $calls = count($this->mail->calls);
        $this->upload($owner, "$at/contacts/import", null, ['into' => 'new'], UPLOAD_ERR_INI_SIZE, 11 * 1024 * 1024);
        self::assertSame($calls, count($this->mail->calls));
        $this->mail->answer('contacts/import', 422, ['error' => 'invalid_file', 'line' => 1, 'reason' => 'text outside a vCard']);
        $this->upload($owner, "$at/contacts/import", 'hello', ['into' => self::BOOK]);
        $this->mail->responder = static fn (string $call): array => ['status' => 200, 'body' => ['address_books' => []]];
        $toast = implode(' ', $this->texts($this->dom($this->browser($owner, 'GET', "$at/contacts")), '//*[@data-toast]'));
        self::assertStringContainsString('(line 1): text outside a vCard. Nothing was imported.', $toast);

        // a member sees no form and may not post one
        $member = $this->signIn($this->member($tenant, 'member', 'member@example.com'));
        $calls = count($this->mail->calls);
        $this->upload($member, "$at/calendar/import", $ics, ['into' => self::CAL]);
        self::assertSame($calls, count($this->mail->calls));
    }

    /**
     * An import form sent with a file as a browser sends multipart: the bytes in Request::$files.
     *
     * @param array{token: string, csrf: string} $session
     * @param array<string, string> $form
     */
    private function upload(array $session, string $path, ?string $bytes, array $form, int $error = UPLOAD_ERR_OK, ?int $size = null): \Mailkern\Http\Response
    {
        $form += ['_csrf' => $session['csrf']];
        $files = ['file' => ['error' => $error, 'size' => $size ?? strlen((string) $bytes), 'bytes' => $error === UPLOAD_ERR_OK ? $bytes : null]];
        return $this->services->httpKernel()->handle(new \Mailkern\Http\Request('POST', $path, 'ui-' . bin2hex(random_bytes(4)), ['user-agent' => 'PHPUnit browser', 'host' => 'mailkern.example', 'content-type' => 'multipart/form-data; boundary=x'], [], '', [\Mailkern\Auth\SessionAuth::COOKIE => $session['token']], $form, '10.0.0.4', null, $files));
    }
}
