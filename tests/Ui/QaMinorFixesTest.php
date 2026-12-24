<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Ui\MailDomainPages;

/**
 * Item B of the browser QA (work item #708): the minor and cosmetic reports 6 to 23 and the odd findings decided to
 * fix, each through the real kernel as a signed-in person.
 */
final class QaMinorFixesTest extends AppTestCase
{
    use SendingFixtures;

    private const string CONN = 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ';

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    /** @return list<string> */
    private function values(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($x->query($query) ?: []));
    }

    /** Report 6: a whole recipient address finds the messages to it; recipients are encrypted, so only exactly. */
    public function testMessageSearchFindsARecipientAddress(): void
    {
        $tenant = $this->tenant('Acme');
        $this->readyToSend($tenant);
        $owner = $this->member($tenant, 'owner', 'owner@example.com');
        $this->sendAs($this->actorFor($owner), $tenant, ['to' => ['reader@example.org'], 'subject' => 'First']);
        $this->sendAs($this->actorFor($owner), $tenant, ['to' => ['other@example.org'], 'subject' => 'Second']);
        $session = $this->signIn($owner);
        $base = "/tenants/{$tenant->publicId}/messages";

        $found = $this->dom($this->browser($session, 'GET', $base, query: ['q' => 'Reader@Example.org']));
        self::assertSame(['First'], $this->texts($found, '//tr[@data-row]/td[2]'));
        self::assertSame(['Second'], $this->texts($this->dom($this->browser($session, 'GET', $base, query: ['q' => 'Second'])), '//tr[@data-row]/td[2]'), 'the subject is searched as before');
    }

    /** Report 8: a message the mail server handed over and its mail trace link to each other. */
    public function testATraceAndTheMessageItWasSentAsLinkToEachOther(): void
    {
        $tenant = $this->tenant('Acme');
        $this->readyToSend($tenant);
        $this->services->mailDirectory()->addDomain($tenant, 'mail.example.com', Actor::system());
        $owner = $this->member($tenant, 'owner', 'owner@example.com');
        $trace = self::CONN . '.1';
        $sent = $this->sendAs($this->actorFor($owner), $tenant, ['to' => ['reader@example.org'], 'subject' => 'From a mail program'], 'mk-mail:' . $trace);
        $message = $sent['messages'][0]->publicId;
        $events = json_decode((string) json_encode([
            ['trace_id' => self::CONN, 'seq' => 1, 'at' => '2026-12-06T12:00:00Z', 'event' => 'connected', 'data' => (object) ['remote_ip' => '192.0.2.10', 'remote_port' => 40000, 'listener' => 'submissions', 'tls' => true]],
            ['trace_id' => $trace, 'seq' => 1, 'at' => '2026-12-06T12:00:01Z', 'event' => 'mail_from', 'address' => 'news@news-published.example', 'tenant' => $tenant->publicId, 'data' => (object) []],
            ['trace_id' => $trace, 'seq' => 2, 'at' => '2026-12-06T12:00:02Z', 'event' => 'outbound_handed', 'tenant' => $tenant->publicId, 'data' => (object) ['recipients' => 1]],
        ]), false);
        self::assertIsArray($events);
        $this->services->mailTrace()->ingest($events);
        $session = $this->signIn($owner);

        $page = $this->dom($this->browser($session, 'GET', "/tenants/{$tenant->publicId}/messages/$message"));
        self::assertSame(["/tenants/{$tenant->publicId}/mail-traces/$trace"], $this->values($page, '//a[@data-trace-link]/@href'));
        $tracePage = $this->dom($this->browser($session, 'GET', "/tenants/{$tenant->publicId}/mail-traces/$trace"));
        self::assertSame(["/tenants/{$tenant->publicId}/messages/$message"], $this->values($tracePage, '//a[@data-message-link]/@href'));

        // the API says it as well, and filters by it
        $api = $this->call($this->actorFor($owner), 'messages.list', ['tenant' => $tenant->publicId], ['trace_id' => $trace]);
        self::assertSame([[$message, $trace]], array_map(static fn (array $m): array => [$m['id'], $m['trace_id']], $api->body['data']));
        $this->assertMatchesResponseSchema('messages.list', 200, $api->body);

        // a member holds mail_traces:read too since #873, so they get the link and the page
        $member = $this->signIn($this->member($tenant, 'member', 'member@example.com'));
        self::assertSame(["/tenants/{$tenant->publicId}/mail-traces/$trace"], $this->values($this->dom($this->browser($member, 'GET', "/tenants/{$tenant->publicId}/messages/$message")), '//a[@data-trace-link]/@href'));
        self::assertSame(200, $this->browser($member, 'GET', "/tenants/{$tenant->publicId}/mail-traces/$trace")->status);
    }

    /** Report 10: validator messages are written for people, with the form's names and the largest value allowed. */
    public function testValidatorMessagesAreWrittenForPeople(): void
    {
        $tenant = $this->tenant('Acme');
        $this->services->mailDirectory()->addDomain($tenant, 'mail.example.com', Actor::system());
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $t = "/tenants/{$tenant->publicId}";

        $webhook = $this->dom($this->browser($owner, 'POST', "$t/webhooks", ['url' => '', 'description' => '']));
        self::assertSame(['URL is required.'], $this->texts($webhook, '//*[@data-error-for="url"]'));
        self::assertSame(['Choose at least one value for events.'], $this->texts($webhook, '//*[@data-error-for="event_types"]'));

        $key = $this->dom($this->browser($owner, 'POST', "$t/api-keys", ['name' => 'No scopes']));
        self::assertSame(['Choose at least one scope: a key without one can do nothing.'], $this->texts($key, '//*[@data-error-for="scopes"]'));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM api_keys WHERE tenant_id = ?', [$tenant->id]), 'report 12: no key without a scope');

        $mailbox = $this->dom($this->browser($owner, 'POST', "$t/mailboxes", ['address' => 'box@mail.example.com', 'password' => 'Plenty-long-and-odd-42', 'bytes' => '9999999999999999', 'messages' => '', 'protocols' => ['imap'], 'state' => 'active', 'per_hour' => '', 'per_day' => '']));
        $quota = implode(' ', $this->texts($mailbox, '//*[@data-error-for="bytes"]'));
        self::assertStringContainsString('1 TiB', $quota);
        self::assertStringNotContainsString('Bytes', $quota);
        foreach ([$webhook, $key, $mailbox] as $x) {
            $all = implode(' ', $this->texts($x, '//*[@data-error-for]'));
            self::assertDoesNotMatchRegularExpression('/\.\.|\b0 must|Array should/', $all);
        }
    }

    /** Report 15: every field error of a submit at once, and a backwards trace range says why. */
    public function testEveryFieldErrorOfASubmitShowsAtOnce(): void
    {
        $tenant = $this->tenant('Acme');
        $this->readyToSend($tenant);
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $empty = $this->browser($owner, 'POST', "/tenants/{$tenant->publicId}/messages", ['from' => '', 'to' => '', 'subject' => '', 'text' => '']);
        self::assertSame(422, $empty->status);
        $x = $this->dom($empty);
        foreach (['from' => 'From is required.', 'to' => 'To is required.', 'subject' => 'Subject is required.'] as $field => $message) {
            self::assertSame([$message], $this->texts($x, "//*[@data-error-for='$field']"), $field);
        }

        $operator = $this->signIn($this->operator());
        $user = $this->dom($this->browser($operator, 'POST', '/users', ['email' => '', 'name' => '']));
        self::assertNotSame([''], $this->texts($user, '//*[@data-error-for="email"]'));
        self::assertNotSame([], $this->texts($user, '//*[@data-error-for="email"]'));
        self::assertSame(['Name is required.'], $this->texts($user, '//*[@data-error-for="name"]'));

        $backwards = $this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/mail-traces", query: ['since' => '2026-12-06T12:00', 'until' => '2026-12-06T11:00']);
        self::assertSame(422, $backwards->status);
        self::assertSame(['First event from must be before Until.'], $this->texts($this->dom($backwards), '//*[@data-error-for="since"]'));
    }

    /** Report 16: a form the role cannot send is "Not allowed" by its address; the role text says what a viewer does. */
    public function testAViewerGetsNotAllowedForFormsOpenedByTheirAddress(): void
    {
        $tenant = $this->tenant('Acme');
        $this->services->mailDirectory()->addDomain($tenant, 'mail.example.com', Actor::system());
        $box = $this->services->mailDirectory()->addMailbox($tenant, 'box@mail.example.com', 'mailkern-mailbox-password', Actor::system());
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));
        $t = "/tenants/{$tenant->publicId}";
        foreach (["$t/api-keys/new", "$t/members/new", "$t/webhooks/new", "$t/mailboxes/new", "$t/suppressions/new", "$t/suppressions/import", "$t/messages/new", "$t/mailboxes/{$box->publicId}/edit"] as $path) {
            $page = $this->browser($viewer, 'GET', $path);
            self::assertSame(403, $page->status, $path);
            self::assertSame(0, $this->dom($page)->query('//form[@data-validate]')->length, "$path shows no live form");
        }
        self::assertSame(200, $this->browser($viewer, 'GET', "$t/messages")->status, 'the lists stay readable');
        self::assertSame(403, $this->browser($viewer, 'GET', '/audit')->status);
        self::assertSame(403, $this->browser($viewer, 'GET', '/tenants/new')->status, 'a platform form is for operators');

        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $help = implode(' ', $this->texts($this->dom($this->browser($owner, 'GET', "$t/members/new")), '//*[@data-field="role"]//p'));
        self::assertStringContainsString('Viewer: reads the lists of messages', $help);
        self::assertStringContainsString('changes nothing', $help);
    }

    /** Report 19, and the "All" filter: an over-long search is cut, never an error page; All shows deleted tenants as Deleted. */
    public function testTheTenantsListCutsALongSearchAndHasAnAllTab(): void
    {
        $live = $this->tenant('Alpha');
        $gone = $this->tenant('Bravo');
        $this->services->tenantService()->delete($this->operatorActor(), $gone->publicId);
        $operator = $this->signIn($this->operator());

        $long = $this->browser($operator, 'GET', '/tenants', query: ['q' => 'Alpha' . str_repeat('x', 295)]);
        self::assertSame(200, $long->status);
        $messages = $this->browser($operator, 'GET', "/tenants/{$live->publicId}/messages", query: ['q' => str_repeat('y', 300)]);
        self::assertSame(200, $messages->status);

        $all = $this->dom($this->browser($operator, 'GET', '/tenants', query: ['state' => 'all']));
        self::assertSame(['Active', 'Deleted', 'All'], $this->texts($all, '//*[@data-tab]'));
        self::assertSame('page', $all->query('//*[@data-tab="all"]/@aria-current')->item(0)?->nodeValue);
        $rows = $this->values($all, '//tr/@data-row');
        sort($rows);
        $both = [$gone->publicId, $live->publicId];
        sort($both);
        self::assertSame($both, $rows, 'All lists the live and the deleted tenant');
        self::assertSame(['Restore', 'Delete permanently'], $this->texts($all, "//*[@data-kebab-for='{$gone->publicId}']//*[@role='menuitem']"));

        // report 22: a deleted tenant's status says Deleted, and the retention column gives way on that tab
        $deleted = $this->dom($this->browser($operator, 'GET', '/tenants', query: ['state' => 'deleted']));
        self::assertSame(['Deleted'], $this->texts($deleted, "//tr[@data-row='{$gone->publicId}']//*[@data-status-deleted]"));
        self::assertSame(['Name', 'Id', 'Status', 'Created', 'Deleted'], array_values(array_filter($this->texts($deleted, '//thead//th'), static fn (string $s): bool => $s !== 'Actions')));
    }

    /** Report 11: Check now names what is missing in words; optional SRV records are a hint, never the verdict. */
    public function testCheckNowSaysWhatIsMissingInWords(): void
    {
        $record = static fn (string $purpose, string $status, bool $required = true): array => ['purpose' => $purpose, 'status' => $status, 'required' => $required];
        $complete = MailDomainPages::checkSummary(
            [$record('mx', 'found'), $record('spf', 'found'), $record('dmarc', 'found'), $record('srv_submissions', 'missing', false), $record('srv_imaps', 'missing', false)],
        );
        self::assertTrue($complete['complete']);
        // #1863: the DKIM that counts is SES's, which this check does not look at: it says where that is
        self::assertSame('Checked. Every required record is in place: MX, SPF and DMARC. SES signs the mail: whether its DKIM works is under "DKIM in SES", on the domain\'s page under Sending domains. Optional and not found: Sending (submission, port 465) and IMAP (port 993). They help mail programs find the server; mail works without them.', $complete['text']);

        $incomplete = MailDomainPages::checkSummary(
            [$record('mx', 'found'), $record('spf', 'missing'), $record('dmarc', 'mismatch'), $record('srv_pop3s', 'missing', false)],
        );
        self::assertFalse($incomplete['complete']);
        self::assertStringStartsWith('Checked. Missing: SPF. Not as shown below: DMARC. Mail needs these: publish them', $incomplete['text']);
        self::assertStringContainsString('"DKIM in SES"', $incomplete['text']);
        $withoutMx = MailDomainPages::checkSummary([$record('spf', 'found'), $record('dmarc', 'found')]);
        self::assertStringStartsWith('Checked. Every required record is in place: SPF and DMARC.', $withoutMx['text'], 'MX is named only where it is shown');
        foreach ([$complete['text'], $incomplete['text']] as $text) {
            self::assertDoesNotMatchRegularExpression('/SRV_|srv_|_found|Every record is in place/', $text);
        }
        self::assertStringNotContainsString('Every required record', $incomplete['text']);
    }

    /** Report 20: a child tenant's edit page has its parent in the breadcrumb and a child's help; it cannot have children. */
    public function testAChildTenantsPagesSayWhatItIs(): void
    {
        $parent = $this->tenant('Parent Co');
        $child = $this->services->tenantService()->createChild($this->operatorActor(), $parent->publicId, ['name' => 'Customer One']);
        $operator = $this->signIn($this->operator());

        $edit = $this->dom($this->browser($operator, 'GET', "/tenants/{$child->publicId}/edit"));
        self::assertSame(['Tenants', 'Parent Co'], $this->texts($edit, '//*[@data-breadcrumb]/a'));
        self::assertSame("/tenants/{$parent->publicId}/children", $edit->query('//*[@data-breadcrumb]/a[2]/@href')->item(0)?->nodeValue);
        $help = implode(' ', $this->texts($edit, '//*[@data-field="daily_messages"]//p'));
        self::assertStringContainsString('no limit of its own', $help);
        self::assertStringNotContainsString('Leave empty for no limit.', $help);

        $children = $this->dom($this->browser($operator, 'GET', "/tenants/{$child->publicId}/children"));
        self::assertSame(1, $children->query('//*[@data-no-children]')->length);
        self::assertSame(0, $children->query("//a[@href='/tenants/{$child->publicId}/children/new']")->length);
        self::assertSame(403, $this->browser($operator, 'GET', "/tenants/{$child->publicId}/children/new")->status);
    }

    /** Report 21: a cancelled message reads plainly; the delete dialog names the subject; a scheduled send says when. */
    public function testTheMessagePageReadsPlainly(): void
    {
        $tenant = $this->tenant('Acme');
        $this->readyToSend($tenant);
        $owner = $this->member($tenant, 'owner', 'owner@example.com');
        $sent = $this->sendAs($this->actorFor($owner), $tenant, ['subject' => 'Winter sale', 'scheduled_at' => '2026-12-06T09:00:00Z']);
        $id = $sent['messages'][0]->publicId;
        $session = $this->signIn($owner);
        $base = "/tenants/{$tenant->publicId}/messages";

        $this->browser($session, 'POST', "$base/$id/cancel");
        $page = $this->dom($this->browser($session, 'GET', "$base/$id"));
        self::assertSame(['Cancelled'], $this->texts($page, '//*[@data-state]//*[@data-badge]'));
        self::assertSame(0, $page->query('//*[@data-reason]')->length, 'no "cancelled" after "Cancelled"');
        self::assertSame(['No: it was not sent'], $this->texts($page, '//*[@data-accepted]'));
        self::assertDoesNotMatchRegularExpression('/\d{4}-\d{2}-\d{2}T\d{2}:\d{2}/', implode(' ', $this->texts($page, '//*[@data-timeline]')), 'times in the timeline are written as times');

        $dialog = $this->dom($this->browser($session, 'GET', "$base/$id/delete"));
        self::assertSame(['Delete message "Winter sale" to "reader@example.org"?'], $this->texts($dialog, '//h2'));

        $form = $this->browser($session, 'POST', $base, ['from' => 'news@news-published.example', 'to' => 'later@example.org', 'subject' => 'Later', 'text' => 'Hi', 'scheduled_at' => '2026-12-06T08:30', 'html' => '', 'from_name' => '', 'reply_to' => '', 'tags' => '']);
        self::assertSame(303, $form->status, $form->body);
        self::assertSame(['Message scheduled for 6 Dec 2026, 08:30 UTC.'], $this->texts($this->dom($this->browser($session, 'GET', (string) $form->headers['Location'])), '//*[@data-toast="ok"]/span'));
    }

    /** Report 23 and the odd findings on mailboxes: quota in GiB, CalDAV as written, defaults as placeholders. */
    public function testMailboxPagesUseTheRightWordsAndLeaveDefaultsEmpty(): void
    {
        $tenant = $this->tenant('Acme');
        $this->services->mailDirectory()->addDomain($tenant, 'mail.example.com', Actor::system());
        $box = $this->services->mailDirectory()->addMailbox($tenant, 'box@mail.example.com', 'mailkern-mailbox-password', Actor::system(), 1073741824, null, ['imap', 'caldav']);
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $t = "/tenants/{$tenant->publicId}/mailboxes";

        $list = $this->dom($this->browser($owner, 'GET', $t));
        self::assertSame(['1 GiB'], $this->texts($list, '//*[@data-mailbox-quota]'));
        $page = $this->browser($owner, 'GET', "$t/{$box->publicId}");
        self::assertStringContainsString('CalDAV and CardDAV', $page->body);
        self::assertStringNotContainsString('CALDAV', $page->body);
        self::assertStringContainsString('Quota: 1 GiB.', (string) preg_replace('/\s+/', ' ', $page->body));

        $edit = $this->dom($this->browser($owner, 'GET', "$t/{$box->publicId}/edit"));
        self::assertSame([''], $this->values($edit, '//input[@name="per_hour"]/@value'));
        self::assertSame(['500 (the default)'], $this->values($edit, '//input[@name="per_hour"]/@placeholder'));
        self::assertSame([''], $this->values($edit, '//input[@name="per_day"]/@value'));

        $passwords = $this->dom($this->browser($owner, 'GET', "$t/{$box->publicId}/app-passwords"));
        self::assertStringStartsWith('For box@mail.example.com', $this->texts($passwords, '//h1/following-sibling::p')[0] ?? '');
    }

    /** The odd findings: the mail domain page's Delete, the sign-out note, names on platform usage, the audit actions. */
    public function testTheOddFindingsDecidedToFix(): void
    {
        $tenant = $this->tenant('Acme');
        $domain = $this->services->mailDirectory()->addDomain($tenant, 'mail.example.com', Actor::system());
        $owner = $this->member($tenant, 'owner', 'owner@example.com');
        $session = $this->signIn($owner);
        $at = "/tenants/{$tenant->publicId}/mail-domains/{$domain['public_id']}";
        $page = $this->dom($this->browser($session, 'GET', $at));
        self::assertSame(["$at/delete"], $this->values($page, "//*[@data-kebab-for='{$domain['public_id']}']//*[@data-action='delete']/@data-modal-url"));
        self::assertStringContainsString('mail.<wbr>example.<wbr>com', $this->browser($session, 'GET', $at)->body, 'DNS names wrap at dots only');

        // signing out says so on the sign-in page
        $out = $this->browser($session, 'POST', '/sign-out');
        self::assertSame('/sign-in?signed_out=1', $out->headers['Location'] ?? null);
        $signIn = $this->dom($this->http('GET', '/sign-in', query: ['signed_out' => '1']));
        self::assertSame(['You are signed out.'], $this->texts($signIn, '//*[@data-signed-out]'));

        // platform usage names its tenants, with the id as the link's title
        $operator = $this->signIn($this->operator());
        $this->db->execute("INSERT INTO usage_daily (tenant_id, day, metric, count) VALUES (?, '2026-12-05', 'messages_accepted', 3)", [$tenant->id]);
        $usage = $this->dom($this->browser($operator, 'GET', '/usage', query: ['from' => '2026-12-01', 'to' => '2026-12-05']));
        self::assertSame(['Acme'], $this->texts($usage, '//a[@data-tenant-name]'));
        self::assertSame([$tenant->publicId], $this->values($usage, '//a[@data-tenant-name]/@title'));

        // a webhook's pause and resume are their own actions in the audit log
        $created = $this->services->webhookService()->create($this->actorFor($owner), $tenant->publicId, ['url' => 'http://127.0.0.1:9/ok', 'event_types' => ['*']]);
        $id = $created['endpoint']->publicId;
        $this->services->webhookService()->update($this->actorFor($owner), $tenant->publicId, $id, 1, ['paused' => true]);
        $this->services->webhookService()->update($this->actorFor($owner), $tenant->publicId, $id, 2, ['paused' => false]);
        self::assertSame(['webhook_endpoint.created', 'webhook_endpoint.paused', 'webhook_endpoint.resumed'], array_map('strval', $this->db->column("SELECT action FROM audit_events WHERE action LIKE 'webhook_endpoint.%' ORDER BY id")));
    }
}
