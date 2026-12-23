<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeImapAccountCheck;
use Mailkern\Tests\Fakes\FakeMailImportSource;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Ui\MailboxImportPages;

/**
 * "Import mail" on a mailbox (M8.5 slice I4, #898): owners only; a Microsoft 365 import from the start through the code,
 * the progress with pause, resume and cancel, to its report and "Catch up"; an IMAP import with its refusals said on
 * the form and its password never put back into the page; a full mailbox said as such.
 */
final class MailboxImportPagesTest extends AppTestCase
{
    private const string IMAP_PASSWORD = 'imap-password-never-shown';

    private FakeMailImportSource $source;
    private FakeImapAccountCheck $check;

    protected function setUp(): void
    {
        parent::setUp();
        $this->source = new FakeMailImportSource($this->clock);
        $this->check = new FakeImapAccountCheck();
        $this->services->useMailImportSources(FakeMailImportSource::sources($this->source)->withImap($this->check));
    }

    /** @return list<string> */
    private function values(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->nodeValue)), iterator_to_array($x->query($query) ?: []));
    }

    /** @return array{0: Tenant, 1: string, 2: string} the tenant, the mailbox's id, the page's path */
    private function mailbox(): array
    {
        $tenant = $this->tenant('Acme');
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'example.com']);
        $id = $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'fred@example.com', 'password' => 'mailkern-first-password'])->publicId;
        return [$tenant, $id, "/tenants/{$tenant->publicId}/mailboxes/$id/import"];
    }

    /** @param array<string, mixed> $report */
    private function progress(string $id, array $report): void
    {
        $this->services->mailboxImportService()->reportProgress($id, $report + ['folders_total' => 0, 'folders_done' => 0, 'messages' => 0, 'bytes' => 0, 'errors' => 0]);
    }

    public function testOnlyOwnersSeeTheLinkAndThePage(): void
    {
        [$tenant, $id, $at] = $this->mailbox();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        self::assertSame([$at], $this->values($this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/mailboxes/$id")), '//*[@data-import-link]/a/@href'));
        $page = $this->browser($owner, 'GET', $at);
        self::assertSame(200, $page->status, $page->body);
        self::assertSame(['microsoft_365', 'imap'], $this->values($this->dom($page), '//*[@data-start]/@data-start'));

        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($tenant, $role, "$role@example.com"));
            self::assertSame(0, $this->dom($this->browser($session, 'GET', "/tenants/{$tenant->publicId}/mailboxes/$id"))->query('//*[@data-import-link]')->length, $role);
            self::assertSame(403, $this->browser($session, 'GET', $at)->status, $role);
            self::assertSame(403, $this->browser($session, 'POST', $at, ['source' => 'microsoft_365'])->status, $role);
        }
        $stranger = $this->signIn($this->member($this->tenant('Other'), 'owner', 'stranger@example.com'));
        self::assertSame(404, $this->browser($stranger, 'GET', $at)->status);
        self::assertSame([], $this->source->handles, 'no refused page started a sign-in');
    }

    /** #1855: a shared mailbox has a form of its own, says who is to sign in, explains a refusal, and is caught up as itself. */
    public function testASharedMailboxIsImportedAndCaughtUp(): void
    {
        [$tenant, , $at] = $this->mailbox();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $guide = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/import-sources"));
        self::assertStringContainsString('Mail.Read.Shared', implode(' ', $this->values($guide, '//*[@data-m365-shared-step]')));

        // no address: refused on its field, and no import of the person's own mailbox instead
        $form = ['source' => 'microsoft_365', MailboxImportPages::SHARED_FIELD => '1'];
        $refused = $this->browser($owner, 'POST', $at, $form + [MailboxImportPages::SHARED_ADDRESS_FIELD => ' ']);
        self::assertSame(422, $refused->status, $refused->body);
        $page = $this->dom($refused);
        self::assertNotSame([''], $this->values($page, '//*[@data-error-for="source_mailbox"]'));
        self::assertSame(1, $page->query('//input[@name="include_contacts"][@checked]')->length, 'the other form is as it opens');
        self::assertSame([], $this->source->handles);

        $this->tick();
        self::assertSame(303, $this->browser($owner, 'POST', $at, $form + [MailboxImportPages::SHARED_ADDRESS_FIELD => 'support@example.com'])->status);
        self::assertSame(['FAKE-0001' => 'support@example.com'], $this->source->mailboxes);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertStringContainsString('a person with full access to support@example.com', implode(' ', $this->values($page, '//*[@data-sign-in]//li')));
        self::assertStringContainsString('Mail.Read and Mail.Read.Shared', implode(' ', $this->values($page, '//*[@data-sign-in-expires]')));
        $import = $this->values($page, '//*[@data-current-import]/@data-current-import')[0];

        $this->source->approve('FAKE-0001', 'refresh-token-never-shown', 'person@example.com');
        $this->services->mailboxImportService()->checkSignIns();
        $this->progress($import, ['state' => 'failed', 'reason' => 'mailbox_refused']);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame([MailboxImportPages::REASONS['mailbox_refused']], $this->values($page, '//*[@data-report-reason]'));
        self::assertSame(['· shared mailbox support@example.com, signed in as person@example.com'], $this->values($page, '//*[@data-report]//*[@data-source-mailbox]'));

        // Start again repeats it for the shared mailbox
        self::assertSame(['support@example.com'], $this->values($page, '//*[@data-catch-up]//input[@name="source_mailbox"]/@value'));
        self::assertSame(['1'], $this->values($page, '//*[@data-catch-up]//input[@name="shared"]/@value'));
    }

    public function testAMicrosoft365ImportFromTheCodeToCatchUp(): void
    {
        [$tenant, , $at] = $this->mailbox();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));

        $started = $this->browser($owner, 'POST', $at, ['source' => 'microsoft_365']);
        self::assertSame(303, $started->status, $started->body);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['FAKE-0001'], $this->values($page, '//*[@data-user-code]'));
        self::assertSame([FakeMailImportSource::URI], $this->values($page, '//a[@data-sign-in-uri]/@href'));
        self::assertSame(1, $page->query('//button[@data-copy="#import-code"]')->length);
        self::assertSame(['waiting_for_sign_in'], $this->values($page, '//*[@data-current-import]/@data-state'));
        self::assertSame([(string) MailboxImportPages::REFRESH_SECONDS], $this->values($page, '//*[@data-auto-refresh]/@data-auto-refresh'));
        self::assertSame(0, $page->query('//*[@data-start]')->length, 'no second import while one is under way');
        $import = $this->values($page, '//*[@data-current-import]/@data-current-import')[0];

        // Signed in, then the engine reports: the progress in numbers, pause and cancel.
        $this->source->approve('FAKE-0001', 'refresh-token-never-shown', 'person@example.com');
        $this->services->mailboxImportService()->checkSignIns();
        $this->progress($import, ['state' => 'running', 'folders_total' => 12, 'folders_done' => 5, 'messages' => 1234, 'bytes' => 5 * 1024 * 1024, 'errors' => 2, 'last_error' => 'a message the source could not give']);
        $running = $this->browser($owner, 'GET', $at);
        $page = $this->dom($running);
        self::assertSame(['running'], $this->values($page, '//*[@data-current-import]/@data-state'));
        self::assertSame(['5 of 12', '1,234', '5 MiB', '2'], $this->values($page, '//*[@data-progress]/*[@data-count]/p[2]'));
        self::assertSame(['12'], $this->values($page, '//*[@data-count="folders"]//meter/@max'));
        self::assertSame(['Last error: a message the source could not give'], $this->values($page, '//*[@data-last-error]'));
        self::assertSame(['pause'], $this->values($page, '//*[@data-import-actions]//*[@data-action]/@data-action'));
        self::assertSame(["$at/$import/cancel"], $this->values($page, '//*[@data-kebab-menu]//*[@data-action="cancel"]/@data-modal-url'), 'Cancel is in the ⋮ menu, behind its modal');
        self::assertStringContainsString('person@example.com', $running->body);
        self::assertStringNotContainsString('refresh-token-never-shown', $running->body);

        self::assertSame(303, $this->browser($owner, 'POST', "$at/$import/pause")->status);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['paused'], $this->values($page, '//*[@data-current-import]/@data-state'));
        self::assertSame(['resume'], $this->values($page, '//*[@data-import-actions]//*[@data-action]/@data-action'));
        self::assertSame(1, $page->query('//*[@data-kebab-menu]//*[@data-action="cancel"]')->length);
        self::assertSame([], $this->values($page, '//*[@data-auto-refresh]/@data-auto-refresh'), 'a paused import does not reload the page');
        self::assertSame(303, $this->browser($owner, 'POST', "$at/$import/resume")->status);
        self::assertSame(['queued'], $this->values($this->dom($this->browser($owner, 'GET', $at)), '//*[@data-current-import]/@data-state'));

        // The engine finishes it: the report, and Catch up starts it again with a new code.
        $this->progress($import, ['state' => 'finished', 'folders_total' => 12, 'folders_done' => 12, 'messages' => 2000, 'bytes' => 9 * 1024 * 1024, 'errors' => 2, 'last_error' => 'a message the source could not give']);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['finished'], $this->values($page, '//*[@data-report]/@data-state'));
        self::assertSame(['12 of 12'], $this->values($page, '//*[@data-report-folders]'));
        self::assertSame(['2,000 (9 MiB)'], $this->values($page, '//*[@data-report-messages]'));
        self::assertSame(['2 messages could not be brought over and were left out'], $this->values($page, '//*[@data-report-errors]'));
        self::assertSame(['Catch up'], $this->values($page, '//*[@data-catch-up]//button'));
        $this->tick();
        self::assertSame(303, $this->browser($owner, 'POST', $at, ['source' => 'microsoft_365'])->status);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['FAKE-0002'], $this->values($page, '//*[@data-user-code]'));
        self::assertSame(2, $page->query('//table[@data-resource="mailbox_imports"]//tr[@data-row]')->length);

        // Cancel, behind its modal.
        $current = $this->values($page, '//*[@data-current-import]/@data-current-import')[0];
        $modal = $this->dom($this->browser($owner, 'GET', "$at/$current/cancel"));
        self::assertSame(1, $modal->query('//form[@action="' . "$at/$current/cancel" . '"]')->length);
        self::assertSame(303, $this->browser($owner, 'POST', "$at/$current/cancel")->status);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['cancelled'], $this->values($page, '//*[@data-report]/@data-state'));
        self::assertSame(['Start again'], $this->values($page, '//*[@data-catch-up]//button'));
        $again = $this->dom($this->browser($owner, 'GET', "$at/$current/cancel"));
        self::assertSame(0, $again->query('//form')->length, 'an ended import cannot be cancelled again');
    }

    /** #1117: the checkbox, off by default; ticked, the sign-in asks for the archive and the report counts it apart. */
    public function testTheOnlineArchiveIsOptInAndReportedApart(): void
    {
        [$tenant, , $at] = $this->mailbox();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $page = $this->dom($this->browser($owner, 'GET', $at));
        $box = $page->query('//*[@data-start="microsoft_365"]//input[@type="checkbox"][@name="include_archive"]');
        self::assertSame(1, $box->length);
        self::assertFalse($box->item(0) instanceof \DOMElement && $box->item(0)->hasAttribute('checked'), 'off by default');
        self::assertSame(['Include the Online Archive (Microsoft preview)'], $this->values($page, '//*[@data-start="microsoft_365"]//label[input[@data-include-archive]]/span'));

        self::assertSame(303, $this->browser($owner, 'POST', $at, ['source' => 'microsoft_365', 'include_archive' => '1'])->status);
        self::assertSame(['FAKE-0001' => true], $this->source->archives);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(1, $page->query('//*[@data-sign-in-archive]')->length, 'the sign-in says it asks User.Read.All too');
        $import = $this->values($page, '//*[@data-current-import]/@data-current-import')[0];
        $this->source->approve('FAKE-0001', 'refresh-token-never-shown', 'person@example.com');
        $this->services->mailboxImportService()->checkSignIns();
        $this->progress($import, ['state' => 'running', 'folders_total' => 20, 'folders_done' => 5, 'messages' => 1000, 'bytes' => 1024, 'archive_messages' => 400]);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['600 from the mailbox, 400 from the Online Archive'], $this->values($page, '//*[@data-count-archive]'));

        $this->progress($import, ['state' => 'finished', 'folders_total' => 20, 'folders_done' => 20, 'messages' => 3000, 'bytes' => 1024, 'archive_messages' => 1200]);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['1,800'], $this->values($page, '//*[@data-report-mailbox-messages]'));
        self::assertSame(['1,200 (a Microsoft preview)'], $this->values($page, '//*[@data-report-archive-messages]'));
        self::assertSame(['1'], $this->values($page, '//*[@data-catch-up]//input[@name="include_archive"]/@value'), 'Catch up repeats it with the archive');
        // a catch-up of it asks for the archive again
        $this->tick();
        self::assertSame(303, $this->browser($owner, 'POST', $at, ['source' => 'microsoft_365', 'include_archive' => '1'])->status);
        self::assertTrue($this->source->archives['FAKE-0002']);
    }

    /**
     * #1147 S4: the ticks, the mail always and the contacts on when the page opens; ticked, the sign-in asks for the
     * contacts and the progress, the report and the list count them; unticked, the import is of the mail alone.
     */
    public function testTheContactsAreTickedAndCounted(): void
    {
        [$tenant, , $at] = $this->mailbox();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $page = $this->dom($this->browser($owner, 'GET', $at));
        $mail = $page->query('//*[@data-start="microsoft_365"]//input[@data-bring-mail]');
        self::assertSame(1, $mail->length);
        self::assertTrue($mail->item(0) instanceof \DOMElement && $mail->item(0)->hasAttribute('checked') && $mail->item(0)->hasAttribute('disabled'), 'the mail is always brought');
        $contacts = $page->query('//*[@data-start="microsoft_365"]//input[@type="checkbox"][@name="' . MailboxImportPages::CONTACTS_FIELD . '"]');
        self::assertSame(1, $contacts->length);
        self::assertTrue($contacts->item(0) instanceof \DOMElement && $contacts->item(0)->hasAttribute('checked'), 'on when the page opens');

        self::assertSame(303, $this->browser($owner, 'POST', $at, ['source' => 'microsoft_365', MailboxImportPages::CONTACTS_FIELD => '1'])->status);
        self::assertSame(['FAKE-0001' => true], $this->source->contacts);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertStringContainsString('Contacts.Read', implode(' ', $this->values($page, '//*[@data-sign-in-expires]')));
        $import = $this->values($page, '//*[@data-current-import]/@data-current-import')[0];
        $this->source->approve('FAKE-0001', 'refresh-token-never-shown', 'person@example.com');
        $this->services->mailboxImportService()->checkSignIns();
        $this->progress($import, ['state' => 'running', 'folders_total' => 4, 'folders_done' => 4, 'messages' => 10, 'bytes' => 1024, 'contacts' => ['imported' => 1, 'left_out' => 0]]);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['1 contact into the address books'], $this->values($page, '//*[@data-count-contacts]'));

        $this->progress($import, ['state' => 'finished', 'folders_total' => 4, 'folders_done' => 4, 'messages' => 10, 'bytes' => 1024, 'contacts' => ['imported' => 250, 'left_out' => 2]]);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['250 into the address books; 2 could not be converted or were too large, and were left out'], $this->values($page, '//*[@data-report-contacts]'));
        self::assertSame(['1'], $this->values($page, '//*[@data-catch-up]//input[@name="' . MailboxImportPages::CONTACTS_FIELD . '"]/@value'), 'Catch up repeats it with the contacts');

        // unticked: the mail alone, as before, and no contacts' words
        $this->tick();
        self::assertSame(303, $this->browser($owner, 'POST', $at, ['source' => 'microsoft_365'])->status);
        self::assertFalse($this->source->contacts['FAKE-0002']);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertStringNotContainsString('Contacts.Read', implode(' ', $this->values($page, '//*[@data-sign-in-expires]')));
        self::assertSame(['250 contacts'], $this->values($page, '//*[@data-row-contacts]'), 'the list counts the first import\'s contacts');
    }

    /**
     * #1697 S4: the calendar's tick, on when the page opens; ticked, the sign-in asks for the calendars, and the
     * progress, the report (with what was left out, lost and skipped, in words) and the list count the events.
     */
    public function testTheCalendarIsTickedAndCounted(): void
    {
        [$tenant, , $at] = $this->mailbox();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $tick = $this->dom($this->browser($owner, 'GET', $at))->query('//*[@data-start="microsoft_365"]//input[@type="checkbox"][@name="' . MailboxImportPages::CALENDAR_FIELD . '"]');
        self::assertSame(1, $tick->length);
        self::assertTrue($tick->item(0) instanceof \DOMElement && $tick->item(0)->hasAttribute('checked'), 'on when the page opens');

        self::assertSame(303, $this->browser($owner, 'POST', $at, ['source' => 'microsoft_365', MailboxImportPages::CONTACTS_FIELD => '1', MailboxImportPages::CALENDAR_FIELD => '1'])->status);
        self::assertSame([['FAKE-0001' => true], ['FAKE-0001' => true]], [$this->source->contacts, $this->source->calendars]);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertStringContainsString('Mail.Read, Contacts.Read and Calendars.Read', implode(' ', $this->values($page, '//*[@data-sign-in-expires]')));
        $import = $this->values($page, '//*[@data-current-import]/@data-current-import')[0];
        $this->source->approve('FAKE-0001', 'refresh-token-never-shown', 'person@example.com');
        $this->services->mailboxImportService()->checkSignIns();
        $this->progress($import, ['state' => 'running', 'folders_total' => 4, 'folders_done' => 4, 'messages' => 10, 'bytes' => 1024, 'calendar' => ['imported' => 1, 'left_out' => 0]]);
        self::assertSame(['1 event into the calendars'], $this->values($this->dom($this->browser($owner, 'GET', $at)), '//*[@data-count-calendar]'));

        $this->progress($import, ['state' => 'finished', 'folders_total' => 4, 'folders_done' => 4, 'messages' => 10, 'bytes' => 1024, 'calendar' => [
            'imported' => 1200, 'left_out' => 5, 'reasons' => ['elsewhere' => 1, 'invalid' => 1, 'malformed' => 3],
            'lost' => ['attachments' => 2, 'something_new' => 1], 'skipped_calendars' => ['shared' => 1],
        ]]);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['1,200 events into the calendars; 5 left out'], $this->values($page, '//*[@data-report-calendar]'));
        self::assertSame([
            '1 event left out: already in another calendar of this mailbox',
            '4 events left out: could not be converted',
            '2 attachments were not brought (their events say so)',
            '1 other detail was not kept',
            '1 calendar that someone else shares was not brought',
        ], $this->values($page, '//*[@data-report-calendar-notes]/li'));
        self::assertStringContainsString('sends its attendees an update', implode(' ', $this->values($page, '//*[@data-report-calendar-meetings]')));
        self::assertSame(['1'], $this->values($page, '//*[@data-catch-up]//input[@name="' . MailboxImportPages::CALENDAR_FIELD . '"]/@value'), 'Catch up repeats it with the calendars');

        // the contacts alone: no calendar asked and none of its words
        $this->tick();
        self::assertSame(303, $this->browser($owner, 'POST', $at, ['source' => 'microsoft_365', MailboxImportPages::CONTACTS_FIELD => '1'])->status);
        self::assertFalse($this->source->calendars['FAKE-0002']);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        $asks = implode(' ', $this->values($page, '//*[@data-sign-in-expires]'));
        self::assertStringContainsString('Mail.Read and Contacts.Read', $asks);
        self::assertStringNotContainsString('Calendars.Read', $asks);
        self::assertSame(['1,200 events'], $this->values($page, '//*[@data-row-calendar]'));

        // the calendars alone: brought without the contacts
        $service = $this->services->mailboxImportService();
        $this->source->decline('FAKE-0002');
        $service->checkSignIns();
        $this->tick();
        self::assertSame(303, $this->browser($owner, 'POST', $at, ['source' => 'microsoft_365', MailboxImportPages::CALENDAR_FIELD => '1'])->status);
        self::assertSame([false, true], [$this->source->contacts['FAKE-0003'], $this->source->calendars['FAKE-0003']]);
    }

    /** #1147 S4, #1697 S4: the guide under Import sources lists each kind's permission. */
    public function testTheAppGuideListsEachPermission(): void
    {
        [$tenant] = $this->mailbox();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $guide = $this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/import-sources");
        self::assertSame(200, $guide->status, $guide->body);
        $steps = implode(' ', $this->values($this->dom($guide), '//*[@data-m365-setup]//li'));
        self::assertStringContainsString('Mail.Read', $steps);
        self::assertStringContainsString('Contacts.Read', $steps);
        self::assertStringContainsString('Calendars.Read', $steps);
        self::assertStringContainsString('ShortNotes.Read', $steps);
    }

    /** #1697 S2b: the notes' tick, on when the page opens, with its sign-in, counts, report in words and catch-up. */
    public function testTheNotesAreTickedAndCounted(): void
    {
        [$tenant, , $at] = $this->mailbox();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $tick = $this->dom($this->browser($owner, 'GET', $at))->query('//*[@data-start="microsoft_365"]//input[@type="checkbox"][@name="' . MailboxImportPages::NOTES_FIELD . '"]');
        self::assertSame(1, $tick->length);
        self::assertTrue($tick->item(0) instanceof \DOMElement && $tick->item(0)->hasAttribute('checked'), 'on when the page opens');

        self::assertSame(303, $this->browser($owner, 'POST', $at, ['source' => 'microsoft_365', MailboxImportPages::NOTES_FIELD => '1'])->status);
        self::assertSame([false, false, true], [$this->source->contacts['FAKE-0001'], $this->source->calendars['FAKE-0001'], $this->source->notes['FAKE-0001']]);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertStringContainsString('Mail.Read and ShortNotes.Read', implode(' ', $this->values($page, '//*[@data-sign-in-expires]')));
        self::assertStringContainsString('the mail and the notes', implode(' ', $this->values($page, '//*[@data-sign-in]//li')));
        $import = $this->values($page, '//*[@data-current-import]/@data-current-import')[0];
        $this->source->approve('FAKE-0001', 'refresh-token-never-shown', 'person@example.com');
        $this->services->mailboxImportService()->checkSignIns();
        $counts = ['folders_total' => 4, 'folders_done' => 4, 'messages' => 10, 'bytes' => 1024];
        $this->progress($import, ['state' => 'running', 'notes' => ['imported' => 1, 'left_out' => 0]] + $counts);
        self::assertSame(['1 note into Notes'], $this->values($this->dom($this->browser($owner, 'GET', $at)), '//*[@data-count-notes]'));

        $this->progress($import, ['state' => 'finished', 'notes' => [
            'imported' => 1200, 'left_out' => 4, 'reasons' => ['invalid' => 1, 'malformed' => 2, 'too_large' => 1],
            'lost' => ['attachments' => 1, 'categories' => 2], 'skipped_folders' => ['notes' => 1],
        ]] + $counts);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['1,200 notes into Notes; 4 left out'], $this->values($page, '//*[@data-report-notes]'));
        self::assertSame([
            '3 notes left out: could not be converted',
            '1 note left out: larger than a note here can be',
            '1 picture or attachment was not brought',
            '2 categories could not be kept',
            '1 mail folder called Notes was left out of the mail, so no note comes twice (if it holds ordinary mail, import again without Notes)',
        ], $this->values($page, '//*[@data-report-note-remarks]/li'));
        self::assertSame(['1'], $this->values($page, '//*[@data-catch-up]//input[@name="' . MailboxImportPages::NOTES_FIELD . '"]/@value'), 'Catch up repeats it with the notes');
        self::assertSame([], $this->values($page, '//*[@data-catch-up]//input[@name="' . MailboxImportPages::CALENDAR_FIELD . '"]/@value'));

        // the mail alone: nothing of the notes is asked or said
        $this->tick();
        self::assertSame(303, $this->browser($owner, 'POST', $at, ['source' => 'microsoft_365'])->status);
        self::assertFalse($this->source->notes['FAKE-0002']);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertStringNotContainsString('ShortNotes.Read', implode(' ', $this->values($page, '//*[@data-sign-in]')));
        self::assertSame(['1,200 notes'], $this->values($page, '//*[@data-row-notes]'), 'the list counts the first import\'s notes');
    }

    /** #1117: the consent refusal, explained on the page; a sign-in without the archive gets no archive words. */
    public function testTheConsentRefusalIsExplained(): void
    {
        [$tenant, $mailbox, $at] = $this->mailbox();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        self::assertSame(303, $this->browser($owner, 'POST', $at, ['source' => 'microsoft_365', 'include_archive' => '1'])->status);
        $this->source->needsAdminConsent('FAKE-0001');
        $this->services->mailboxImportService()->checkSignIns();
        $page = $this->dom($this->browser($owner, 'GET', $at));
        $why = implode(' ', $this->values($page, '//*[@data-report-reason]'));
        self::assertStringContainsString('administrator', $why);
        self::assertStringContainsString('User.Read.All', $why);
        self::assertStringContainsString('without "Include the Online Archive"', $why);
        self::assertSame(1, $page->query('//*[@data-start="microsoft_365"]')->length, 'it can be started again without the archive');

        // the same refusal for an import without the archive names no archive
        $this->tick();
        self::assertSame(303, $this->browser($owner, 'POST', $at, ['source' => 'microsoft_365'])->status);
        self::assertFalse($this->source->archives['FAKE-0002']);
        $this->source->needsAdminConsent('FAKE-0002');
        $this->services->mailboxImportService()->checkSignIns();
        $page = $this->dom($this->browser($owner, 'GET', $at));
        $why = implode(' ', $this->values($page, '//*[@data-report-reason]'));
        self::assertStringContainsString('administrator', $why);
        self::assertStringNotContainsString('Online Archive', $why);
        self::assertSame(0, $page->query('//*[@data-report-archive-messages] | //*[@data-catch-up]//input[@name="include_archive"]')->length);
        // and a declined sign-in with the archive names the administrator's approval as the likely cause
        self::assertStringContainsString('Need admin approval', MailboxImportPages::reasonText(['state_reason' => 'sign_in_declined', 'include_archive' => true]) ?? '');
        self::assertSame(MailboxImportPages::REASONS['sign_in_declined'], MailboxImportPages::reasonText(['state_reason' => 'sign_in_declined', 'include_archive' => false]));
        self::assertNotSame('', $mailbox);
    }

    public function testAnImapImportSaysItsRefusalsOnTheFormAndCatchesUp(): void
    {
        [$tenant, , $at] = $this->mailbox();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));

        // A wrong password: said under the field, the rest kept, the password not.
        $refused = $this->browser($owner, 'POST', $at, ['source' => 'imap', 'host' => 'imap.example.com', 'port' => '', 'username' => 'person@example.com', 'password' => self::IMAP_PASSWORD]);
        self::assertSame(422, $refused->status, $refused->body);
        $page = $this->dom($refused);
        self::assertSame(['The IMAP server refused the login.'], $this->values($page, '//*[@data-error-for="password"]'));
        self::assertSame(['imap.example.com'], $this->values($page, '//input[@name="host"]/@value'));
        self::assertSame(['person@example.com'], $this->values($page, '//input[@name="username"]/@value'));
        self::assertStringNotContainsString(self::IMAP_PASSWORD, $refused->body);

        // A host that is an address, a port out of range: each under its own field.
        foreach (['host' => ['192.0.2.1', ''], 'port' => ['imap.example.com', '70000']] as $field => [$host, $port]) {
            $answer = $this->browser($owner, 'POST', $at, ['source' => 'imap', 'host' => $host, 'port' => $port, 'username' => 'person@example.com', 'password' => 'x']);
            self::assertSame(422, $answer->status, $field);
            $bad = $this->dom($answer);
            self::assertSame([$field], $this->values($bad, '//*[@data-error-for][not(@hidden)]/@data-error-for'), $field);
            self::assertSame(0, $bad->query('//*[@data-form-error]')->length, $field);
        }

        // The right password on another port: started at once, queued.
        $this->check->accounts['imap.example.com:1993/person@example.com'] = self::IMAP_PASSWORD;
        $started = $this->browser($owner, 'POST', $at, ['source' => 'imap', 'host' => 'imap.example.com', 'port' => '1993', 'username' => 'person@example.com', 'password' => self::IMAP_PASSWORD]);
        self::assertSame(303, $started->status, $started->body);
        $page = $this->browser($owner, 'GET', $at);
        self::assertSame(['queued'], $this->values($this->dom($page), '//*[@data-current-import]/@data-state'));
        self::assertStringNotContainsString(self::IMAP_PASSWORD, $page->body);
        $import = $this->values($this->dom($page), '//*[@data-current-import]/@data-current-import')[0];

        // The mailbox fills up: said so, with what to do.
        $this->progress($import, ['state' => 'running', 'folders_total' => 3, 'folders_done' => 1, 'messages' => 10, 'bytes' => 2048]);
        $this->progress($import, ['state' => 'paused', 'reason' => 'quota_full', 'folders_total' => 3, 'folders_done' => 1, 'messages' => 11, 'bytes' => 4096]);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['Paused. ' . MailboxImportPages::REASONS['quota_full']], $this->values($page, '//*[@data-state-text]'));

        // Finished: Catch up opens the form with the account filled in, the password to be entered again.
        self::assertSame(303, $this->browser($owner, 'POST', "$at/$import/resume")->status);
        $this->progress($import, ['state' => 'finished', 'folders_total' => 3, 'folders_done' => 3, 'messages' => 30, 'bytes' => 8192]);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(["$at?catch_up=$import#imap"], $this->values($page, '//*[@data-catch-up]//a/@href'));
        $form = $this->dom($this->browser($owner, 'GET', $at, [], ['catch_up' => $import]));
        self::assertSame(['imap.example.com'], $this->values($form, '//input[@name="host"]/@value'));
        self::assertSame(['1993'], $this->values($form, '//input[@name="port"]/@value'));
        self::assertSame(['person@example.com'], $this->values($form, '//input[@name="username"]/@value'));
        self::assertSame([], $this->values($form, '//input[@name="password"]/@value'));
        self::assertSame(['Catch up'], $this->values($form, '//form[@data-imap-form]//button'));
    }

    public function testASecondImportWhileOneIsUnderWayIsSaidOnThePage(): void
    {
        [$tenant, , $at] = $this->mailbox();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        self::assertSame(303, $this->browser($owner, 'POST', $at, ['source' => 'microsoft_365'])->status);
        // a second tab still shows the form; its start is refused with the reason, and the page shows the import
        $twice = $this->browser($owner, 'POST', $at, ['source' => 'microsoft_365']);
        self::assertSame(409, $twice->status);
        self::assertStringContainsString('has an import that has not ended', $twice->body);
        self::assertSame(1, $this->dom($twice)->query('//*[@data-current-import]')->length);
        self::assertSame(0, $this->dom($twice)->query('//*[@data-auto-refresh]')->length, 'the answer to a POST does not reload itself');
        self::assertSame(1, $this->dom($this->browser($owner, 'GET', $at))->query('//*[@data-auto-refresh]')->length, 'the same import, asked for by GET, does');
    }

    public function testTheAccountOfAnImapImportIsReadBack(): void
    {
        self::assertSame(['host' => 'imap.example.com', 'port' => '', 'username' => 'a@example.com'], MailboxImportPages::imapAccount('imap.example.com/a@example.com'));
        self::assertSame(['host' => 'imap.example.com', 'port' => '1993', 'username' => 'a/b'], MailboxImportPages::imapAccount('imap.example.com:1993/a/b'));
        self::assertSame(['host' => 'imap.example.com', 'port' => '', 'username' => ''], MailboxImportPages::imapAccount('imap.example.com:993'));
    }
}
