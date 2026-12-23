<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeHeldMail;

/**
 * The quarantine screen (M1.11 part 3): the Quarantine tab lists what the mail server held, newest first, with its
 * sender, mailbox and score; Release, Release and allow sender, and Delete go through the API (mk-mail is a fake
 * here); members are told who may look, and another tenant's people see nothing.
 */
final class QuarantinePagesTest extends AppTestCase
{
    private FakeHeldMail $mail;

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeHeldMail();
        $this->services->useHeldMail($this->mail);
    }

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    /** @return array{0: Tenant, 1: list<string>} the tenant and its two held messages' ids, oldest first */
    private function seed(): array
    {
        $tenant = $this->tenant('Acme');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'mail.example.com', Actor::system());
        $directory->addMailbox($tenant, 'one@mail.example.com', 'mailkern-mailbox-password', Actor::system());
        $store = (string) $this->db->value('SELECT store_id FROM mailboxes WHERE address = ?', ['one@mail.example.com']);
        foreach ([1 => 'pest@sender.example', 2 => null] as $n => $sender) {
            $trace = "tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.$n";
            $events = [
                (object) ['trace_id' => $trace, 'seq' => 2, 'at' => "2026-12-07T10:0$n:00Z", 'event' => 'rcpt', 'address' => 'one@mail.example.com', 'data' => (object) ['code' => 250]],
                (object) ['trace_id' => $trace, 'seq' => 3, 'at' => "2026-12-07T10:0$n:01Z", 'event' => 'spam_verdict', 'data' => (object) ['score' => "1$n.0", 'outcome' => 'quarantine']],
                (object) ['trace_id' => $trace, 'seq' => (1 << 20) + 1, 'at' => "2026-12-07T10:0$n:02Z", 'event' => 'quarantined', 'tenant' => $tenant->publicId,
                    'data' => (object) ['mailbox' => $store, 'blob' => str_repeat((string) $n, 32), 'blob_size' => 100 * $n, 'verdict' => 'quarantine']],
            ];
            if ($sender !== null) {
                array_unshift($events, (object) ['trace_id' => $trace, 'seq' => 1, 'at' => "2026-12-07T10:0$n:00Z", 'event' => 'mail_from', 'address' => $sender, 'data' => (object) []]);
            }
            $this->services->mailTrace()->ingest($events);
        }
        $ids = array_map('strval', $this->db->column('SELECT public_id FROM mail_quarantine ORDER BY id'));
        return [$tenant, $ids];
    }

    public function testAnOwnerReleasesAndDeletes(): void
    {
        [$tenant, [$first, $second]] = $this->seed();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/quarantine";

        $list = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame(['Quarantine'], $this->texts($list, '//*[@data-tenant-tabs]/a[@aria-current="page"]'));
        self::assertSame([$second, $first], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($list->query('//tr/@data-row') ?: [])));
        self::assertSame(['pest@sender.example'], $this->texts($list, "//tr[@data-row=\"$first\"]//*[@data-sender]/a[@data-show]"));
        self::assertSame("$base/$first", $list->query("//tr[@data-row=\"$first\"]//a[@data-show]/@href")->item(0)?->nodeValue);
        self::assertSame(['one@mail.example.com', '11.0'], [$this->texts($list, "//tr[@data-row=\"$first\"]//*[@data-mailbox]")[0] ?? null, $this->texts($list, "//tr[@data-row=\"$first\"]//*[@data-score]")[0] ?? null]);
        self::assertSame(1, $list->query("//tr[@data-row=\"$first\"]//form[@data-release-allow]")->length);
        self::assertSame(0, $list->query("//tr[@data-row=\"$second\"]//form[@data-release-allow]")->length, 'no sender known: nothing to allow');
        self::assertSame("/tenants/{$tenant->publicId}/mail-traces/tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1", $list->query("//tr[@data-row=\"$first\"]//a[@data-trace]/@href")->item(0)?->nodeValue);

        // release and allow
        $this->mail->answers[] = ['status' => 200, 'body' => ['folder' => 'f-inbox', 'uid' => 3]];
        $released = $this->browser($owner, 'POST', "$base/$first/release", ['allow_sender' => '1']);
        self::assertSame([303, $base], [$released->status, $released->headers['Location'] ?? null]);
        self::assertSame('released', $this->db->value('SELECT state FROM mail_quarantine WHERE public_id = ?', [$first]));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM mail_sender_rules WHERE action = 'allow' AND sender = 'pest@sender.example'"));
        $after = $this->dom($this->browser($owner, 'GET', $base));
        self::assertStringContainsString('Released into the Inbox', implode(' ', $this->texts($after, '//*[@data-toast]')));
        self::assertSame([$second], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($after->query('//tr/@data-row') ?: [])));

        // Delete is in the row menu and asks first
        self::assertSame(["$base/$second/delete"], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($after->query("//*[@data-kebab-for=\"$second\"]//*[@data-action=\"delete\"]/@data-modal-url") ?: [])));
        $modal = $this->dom($this->browser($owner, 'GET', "$base/$second/delete"));
        self::assertSame(1, $modal->query("//form[@action=\"$base/$second/delete\"]")->length);
        self::assertSame('held', $this->db->value('SELECT state FROM mail_quarantine WHERE public_id = ?', [$second]), 'opening the dialog changes nothing');

        // the mail server away: said, and nothing changes
        $this->mail->fail = true;
        $this->browser($owner, 'POST', "$base/$second/delete");
        self::assertStringContainsString('cannot be reached', implode(' ', $this->texts($this->dom($this->browser($owner, 'GET', $base)), '//*[@data-toast]')));
        self::assertSame('held', $this->db->value('SELECT state FROM mail_quarantine WHERE public_id = ?', [$second]));
        $this->mail->fail = false;
        $this->mail->answers[] = ['status' => 200, 'body' => ['deleted' => true]];
        $this->browser($owner, 'POST', "$base/$second/delete");
        self::assertSame('deleted', $this->db->value('SELECT state FROM mail_quarantine WHERE public_id = ?', [$second]));
        $all = $this->dom($this->browser($owner, 'GET', $base, query: ['state' => 'all']));
        self::assertSame(['Deleted', 'Released'], $this->texts($all, '//tr//*[@data-badge]'));
        self::assertSame(0, $all->query('//form[@data-release]')->length, 'nothing left to release');
    }

    /**
     * M6.3: one held message on a page of its own: its header from the mail server (as text, never markup), why it
     * was held with the learned rule of its copy, when it expires, and the actions; the mail server away is said.
     */
    public function testOneHeldMessage(): void
    {
        [$tenant, [$first, $second]] = $this->seed();
        // the first copy was also scored by the tenant's learned filter
        $this->db->execute("UPDATE mail_trace_events SET data = JSON_SET(data, '$.bayes', JSON_OBJECT('rule', 'bayes_99', 'score', '3.5')) WHERE event = 'quarantined' AND trace_id = ?", ['tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1']);
        $this->db->execute("UPDATE mail_trace_events SET data = JSON_SET(data, '$.rules', JSON_ARRAY(JSON_OBJECT('rule', 'gtube', 'score', '1000.0'))) WHERE event = 'spam_verdict' AND trace_id = ?", ['tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1']);
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/quarantine";

        $this->mail->answers[] = ['status' => 200, 'body' => [
            'subject' => '<script>alert(1)</script> Your invoice', 'from' => [['name' => 'Billing', 'email' => 'pest@sender.example']], 'reply_to' => [],
            'to' => [['email' => 'one@mail.example.com']], 'cc' => [], 'more_recipients' => 2, 'date' => '2026-12-07T09:00:00Z', 'message_id' => 'm1@sender.example', 'cut' => false,
        ]];
        $page = $this->browser($owner, 'GET', "$base/$first");
        self::assertSame(200, $page->status, $page->body);
        self::assertStringNotContainsString('<script>alert(1)</script>', $page->body, 'the subject is text');
        $x = $this->dom($page);
        self::assertSame(['Quarantine'], $this->texts($x, '//*[@data-tenant-tabs]/a[@aria-current="page"]'));
        self::assertSame(['<script>alert(1)</script> Your invoice'], $this->texts($x, '//*[@data-subject]'));
        self::assertSame(['Billing <pest@sender.example>'], $this->texts($x, '//*[@data-header="from"]'));
        self::assertSame(['2 more recipients'], $this->texts($x, '//*[@data-header="more"]'));
        self::assertSame(['7 Dec 2026, 09:00 UTC'], $this->texts($x, '//*[@data-header="date"]'));
        self::assertSame(['gtube', 'bayes_99'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($x->query('//*[@data-rules]//tr/@data-rule') ?: [])));
        self::assertSame(1, $x->query('//tr[@data-learned]')->length);
        self::assertStringContainsString('6 Jan 2027', implode(' ', $this->texts($x, '//*[@data-expires]')), 'held 7 Dec, kept 30 days');
        self::assertSame(["$base/$first/release", "$base/$first/release"], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($x->query('//*[@data-actions]//form/@action') ?: [])));
        self::assertSame(["$base/$first/delete"], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($x->query("//*[@data-kebab-for=\"$first\"]//*[@data-action=\"delete\"]/@data-modal-url") ?: [])));
        self::assertSame("/tenants/{$tenant->publicId}/mail-traces/tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1", $x->query('//a[@data-trace]/@href')->item(0)?->nodeValue);
        self::assertSame('headers', $this->mail->calls[0][0] ?? null);

        // the mail server away: the page says so and still offers the actions
        $this->mail->fail = true;
        $away = $this->dom($this->browser($owner, 'GET', "$base/$second"));
        self::assertStringContainsString('cannot be reached', implode(' ', $this->texts($away, '//*[@data-headers-problem]')));
        self::assertSame(1, $away->query('//form[@data-release]')->length);
        self::assertSame(0, $away->query('//form[@data-release-allow]')->length, 'no sender known');
        $this->mail->fail = false;

        // released: no header, no actions, and the mail server is not asked
        $this->mail->answers[] = ['status' => 200, 'body' => ['folder' => 'f-inbox', 'uid' => 3]];
        $this->browser($owner, 'POST', "$base/$first/release");
        $calls = count($this->mail->calls);
        $done = $this->dom($this->browser($owner, 'GET', "$base/$first"));
        self::assertSame(1, $done->query('//*[@data-headers-gone]')->length);
        self::assertSame(0, $done->query('//*[@data-actions]')->length);
        self::assertCount($calls, $this->mail->calls);

        // another tenant's owner finds nothing
        $outsider = $this->signIn($this->member($this->tenant('Other'), 'owner', 'outsider@example.com'));
        self::assertSame(404, $this->browser($outsider, 'GET', "$base/$second")->status);
    }

    /**
     * #1549 (K6): the tab's usage line, for a member too: held copies only against the cap, a warning from 80%, a note
     * above the cap while the oldest are evicted.
     */
    public function testTheUsageLine(): void
    {
        [$tenant] = $this->seed();
        $member = $this->signIn($this->member($tenant, 'member', 'member@example.com'));
        $base = "/tenants/{$tenant->publicId}/quarantine";
        $line = fn (): array => [
            $this->texts($x = $this->dom($this->browser($member, 'GET', $base)), '//*[@data-quarantine-usage]/text()[1]')[0] ?? null,
            (string) $x->query('//*[@data-quarantine-usage]/@data-quarantine-usage')->item(0)?->nodeValue,
        ];
        self::assertSame(['Held: 300 bytes of 1 GB (2 messages)', 'ok'], $line());

        $tenant = $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, $tenant->version, ['limits' => ['quarantine_bytes' => 1 << 20]]);
        $mailboxId = (int) $this->db->value('SELECT id FROM mailboxes WHERE address = ?', ['one@mail.example.com']);
        $add = fn (int $n, int $size, string $state = 'held') => $this->db->insert('mail_quarantine', ['public_id' => 'hld_' . str_pad((string) $n, 26, '0', STR_PAD_LEFT), 'tenant_id' => $tenant->id, 'mailbox_id' => $mailboxId,
            'trace_id' => "tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.$n", 'seq' => (1 << 20) + 1, 'blob_id' => str_pad((string) $n, 32, '0', STR_PAD_LEFT), 'size' => $size,
            'verdict' => 'quarantine', 'held_at' => '2026-12-07 10:00:00.000000', 'state' => $state]);
        $add(10, 5 << 20, 'released'); // not held: not counted
        $add(11, 900_000);
        self::assertSame(['Held: 879 KB of 1 MB (3 messages)', 'warning'], $line());
        $add(12, 900_000);
        self::assertSame(['Held: 1.7 MB of 1 MB (4 messages)', 'evicting'], $line());
        self::assertSame(1, $this->dom($this->browser($member, 'GET', $base))->query('//*[@data-usage-note]')->length);
    }

    /** M6.3: the list for one mailbox only, from a row's mailbox link; the state tabs keep the filter. */
    public function testOneMailboxOnly(): void
    {
        [$tenant] = $this->seed();
        $directory = $this->services->mailDirectory();
        $directory->addMailbox($tenant, 'two@mail.example.com', 'mailkern-mailbox-password', Actor::system());
        $store = (string) $this->db->value('SELECT store_id FROM mailboxes WHERE address = ?', ['two@mail.example.com']);
        $this->services->mailTrace()->ingest([(object) ['trace_id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.3', 'seq' => (1 << 20) + 1, 'at' => '2026-12-07T10:09:00Z', 'event' => 'quarantined', 'tenant' => $tenant->publicId,
            'data' => (object) ['mailbox' => $store, 'blob' => str_repeat('3', 32), 'blob_size' => 300, 'verdict' => 'quarantine']]]);
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/quarantine";

        $all = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame(3, $all->query('//tr[@data-row]')->length);
        $href = (string) $all->query('//tr[1]//a[@data-mailbox-link]/@href')->item(0)?->nodeValue;
        self::assertStringContainsString('mailbox=mbx_', $href);
        $one = $this->dom($this->browser($owner, 'GET', $base, query: ['mailbox' => (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['two@mail.example.com'])]));
        self::assertSame(['two@mail.example.com'], $this->texts($one, '//tr[@data-row]//*[@data-mailbox]'));
        self::assertStringContainsString('two@mail.example.com', implode(' ', $this->texts($one, '//*[@data-mailbox-filter]')));
        self::assertStringContainsString('mailbox=mbx_', (string) $one->query('//*[@data-state="expired"]/@href')->item(0)?->nodeValue);
        // a mailbox id that is not one is ignored, not an error
        self::assertSame(3, $this->dom($this->browser($owner, 'GET', $base, query: ['mailbox' => 'nonsense']))->query('//tr[@data-row]')->length);
    }

    /**
     * #873: members and viewers read the list and one held message, and see no release, allow or delete; a posted
     * form or an API call to release or delete is refused, and the mail server is never asked to do either.
     */
    public function testMembersAndViewersReadOnlyAndOtherTenants(): void
    {
        [$tenant, [$first, $second]] = $this->seed();
        $base = "/tenants/{$tenant->publicId}/quarantine";
        $api = "/v1/tenants/{$tenant->publicId}/quarantine";
        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($tenant, $role, "$role@example.com"));
            $page = $this->browser($session, 'GET', $base);
            self::assertSame(200, $page->status, $role);
            $list = $this->dom($page);
            self::assertSame([$second, $first], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($list->query('//tr/@data-row') ?: [])), $role);
            self::assertSame(['pest@sender.example'], $this->texts($list, "//tr[@data-row=\"$first\"]//*[@data-sender]/a[@data-show]"), $role);
            self::assertSame(0, $list->query('//form[@data-release] | //form[@data-release-allow] | //*[@data-kebab-for] | //*[@data-action="delete"]')->length, "$role: no actions in the list");

            $this->mail->answers[] = ['status' => 200, 'body' => [
                'subject' => 'Your invoice', 'from' => [['email' => 'pest@sender.example']], 'reply_to' => [], 'to' => [['email' => 'one@mail.example.com']],
                'cc' => [], 'more_recipients' => 0, 'date' => '2026-12-07T09:00:00Z', 'message_id' => 'm1@sender.example', 'cut' => false,
            ]];
            $show = $this->browser($session, 'GET', "$base/$first");
            self::assertSame(200, $show->status, $role);
            $one = $this->dom($show);
            self::assertSame(['Your invoice'], $this->texts($one, '//*[@data-subject]'), $role);
            self::assertSame(0, $one->query('//*[@data-actions] | //*[@data-kebab-for] | //*[@data-action="delete"]')->length, "$role: no actions on the page");

            // the forms by URL and the API: refused, nothing changes
            $this->browser($session, 'POST', "$base/$first/release", ['allow_sender' => '1']);
            $this->browser($session, 'POST', "$base/$second/delete");
            self::assertSame(403, $this->httpAs($session, 'POST', "$api/$first/release", ['allow_sender' => false])->status, $role);
            self::assertSame(403, $this->httpAs($session, 'DELETE', "$api/$second")->status, $role);
            self::assertSame(['held', 'held'], array_map('strval', $this->db->column('SELECT state FROM mail_quarantine ORDER BY id')), $role);
            self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM mail_sender_rules WHERE action = 'allow'"), $role);
        }
        self::assertSame(['headers', 'headers'], array_column($this->mail->calls, 0), 'only the header was read: no release, no delete');

        $other = $this->tenant('Other');
        $outsider = $this->signIn($this->member($other, 'owner', 'outsider@example.com'));
        self::assertSame(404, $this->browser($outsider, 'GET', $base)->status);
    }
}
