<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeHeldMail;
use Mailkern\Tests\Support\FakeMailServerHealth;

/**
 * Virus scanning in the admin UI (docs/VIRUS-SCANNING.md section 8, slice V5): the Spam tab's Virus scanning card and
 * its modal, the quarantine's reason, badge, Virus tab and release modal (D25), the trace's row and search badge, the
 * mailbox page's count of sent messages refused for a virus, and the platform dashboard's scanner tile and warnings.
 * mk-mail is a fake here.
 */
final class VirusScanningPagesTest extends AppTestCase
{
    private const string NAME = 'Mailkern.Test.EICAR.UNOFFICIAL';

    private FakeHeldMail $mail;
    private FakeMailServerHealth $health;

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeHeldMail();
        $this->services->useHeldMail($this->mail);
        $this->health = new FakeMailServerHealth();
        $this->services->useMailServerHealth($this->health);
    }

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    public function testTheVirusScanningCard(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/spam";

        // no scanner on the platform: said, settings greyed out but kept
        $page = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame('off', $page->query('//*[@data-virus-card]/@data-scanner-state')->item(0)?->nodeValue);
        self::assertSame(1, $page->query('//*[@data-no-scanner]')->length);
        self::assertSame('true', $page->query('//*[@data-virus-settings]/@aria-disabled')->item(0)?->nodeValue);
        self::assertSame(['on', 'reject', 'defer', 'on'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//*[@data-virus-setting]/@data-value') ?: [])));
        self::assertSame(["$base/virus"], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//*[@data-virus-change]/@data-modal-url') ?: [])));

        // a working scanner, and the last 7 days' counts
        $this->health->scannerOk(4 * 86400, ['scan_signatures_stale']);
        $this->services->usageRecorder()->increment($tenant->id, 'virus_scanned', 5);
        $this->services->usageRecorder()->increment($tenant->id, 'virus_infected', 2);
        $page = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame(0, $page->query('//*[@data-no-scanner]')->length);
        self::assertSame(['ClamAV 1.5.5', '28196'], [$this->texts($page, '//*[@data-scanner-engine]')[0] ?? null, $this->texts($page, '//*[@data-scanner-signatures]')[0] ?? null]);
        self::assertSame(1, $page->query('//*[@data-scanner-warning="scan_signatures_stale"]')->length);
        self::assertSame(['5', '2', '0'], array_map(fn (\DOMNode $n): string => trim((string) ($n instanceof \DOMElement ? $n->getElementsByTagName('strong')->item(0)?->textContent : '')), iterator_to_array($page->query('//*[@data-virus-count]') ?: [])));

        // the modal: each choice says what it does; saving goes through spam_policy.update with the version
        $modal = $this->dom($this->browser($owner, 'GET', "$base/virus"));
        self::assertSame(['on', 'off', 'reject', 'quarantine', 'defer', 'accept', 'on', 'off'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($modal->query('//input[@type="radio"]/@value') ?: [])));
        self::assertStringContainsString('retry (451)', implode(' ', $this->texts($modal, '//*[@data-virus-field="virus_unscanned"]')));
        $saved = $this->browser($owner, 'POST', "$base/virus", ['_version' => '0', 'virus_scan' => 'on', 'virus_action' => 'quarantine', 'virus_unscanned' => 'accept', 'virus_outbound' => 'on']);
        self::assertSame([303, $base], [$saved->status, $saved->headers['Location'] ?? null]);
        self::assertSame(['quarantine', 'accept'], [$this->db->value('SELECT virus_action FROM mail_spam_policies WHERE tenant_id = ?', [$tenant->id]), $this->db->value('SELECT virus_unscanned FROM mail_spam_policies WHERE tenant_id = ?', [$tenant->id])]);
        // a stale version changes nothing; a value not offered neither
        $this->browser($owner, 'POST', "$base/virus", ['_version' => '0', 'virus_scan' => 'off', 'virus_action' => 'reject', 'virus_unscanned' => 'defer', 'virus_outbound' => 'off']);
        $this->browser($owner, 'POST', "$base/virus", ['_version' => '1', 'virus_scan' => 'maybe', 'virus_action' => 'reject', 'virus_unscanned' => 'defer', 'virus_outbound' => 'off']);
        self::assertSame('on', $this->db->value('SELECT virus_scan FROM mail_spam_policies WHERE tenant_id = ?', [$tenant->id]));

        // a member reads, and is not offered the change
        $member = $this->signIn($this->member($tenant, 'member', 'member@example.com'));
        $read = $this->dom($this->browser($member, 'GET', $base));
        self::assertSame([0, 1], [$read->query('//*[@data-virus-change]')->length, $read->query('//*[@data-virus-card]//*[@data-read-only]')->length]);
        $this->browser($member, 'POST', "$base/virus", ['_version' => '1', 'virus_scan' => 'off', 'virus_action' => 'reject', 'virus_unscanned' => 'defer', 'virus_outbound' => 'off']);
        self::assertSame('on', $this->db->value('SELECT virus_scan FROM mail_spam_policies WHERE tenant_id = ?', [$tenant->id]));
    }

    public function testTheQuarantineShowsAndReleasesAVirus(): void
    {
        [$tenant, $spam, $virus] = $this->seed();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/quarantine";

        $list = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame(['Virus: ' . self::NAME], $this->texts($list, "//tr[@data-row=\"$virus\"]//*[@data-reason=\"virus\"]"));
        self::assertSame(['11.0'], $this->texts($list, "//tr[@data-row=\"$spam\"]//*[@data-score]"));
        // a virus hold: Release opens the modal; no form posts straight away, and no allow
        self::assertSame([0, 0, "$base/$virus/release-virus"], [
            $list->query("//tr[@data-row=\"$virus\"]//form[@data-release]")->length,
            $list->query("//tr[@data-row=\"$virus\"]//form[@data-release-allow]")->length,
            $list->query("//tr[@data-row=\"$virus\"]//*[@data-release-virus-open]/@data-modal-url")->item(0)?->nodeValue,
        ]);
        self::assertSame(1, $list->query("//tr[@data-row=\"$spam\"]//form[@data-release-allow]")->length);

        // the Virus tab lists only those
        $tab = $this->dom($this->browser($owner, 'GET', $base, query: ['state' => 'virus']));
        self::assertSame([$virus], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($tab->query('//tr/@data-row') ?: [])));
        self::assertSame(['Virus'], $this->texts($tab, '//*[@data-states]/a[@aria-current="page"]'));

        // its page: the names, engine and signatures in place of the rules
        $this->mail->answers[] = ['status' => 200, 'body' => ['subject' => 'Invoice', 'from' => [['email' => 'someone@sender.example']]]];
        $show = $this->dom($this->browser($owner, 'GET', "$base/$virus"));
        self::assertSame([self::NAME, 'ClamAV 1.5.5', '28196'], [$this->texts($show, '//*[@data-virus-held]//*[@data-virus-names]')[0] ?? null, $this->texts($show, '//*[@data-virus-engine]')[0] ?? null, $this->texts($show, '//*[@data-virus-signatures]')[0] ?? null]);
        self::assertSame([0, 0], [$show->query('//*[@data-rules]')->length, $show->query('//form[@data-release-allow]')->length]);

        // the modal names the virus and asks a second time
        $modal = $this->dom($this->browser($owner, 'GET', "$base/$virus/release-virus"));
        self::assertStringContainsString(self::NAME, $this->texts($modal, '//*[@data-virus-names]')[0] ?? '');
        self::assertSame(['required'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeName, iterator_to_array($modal->query('//input[@name="confirm_virus"]/@required') ?: [])));
        $notVirus = $this->dom($this->browser($owner, 'GET', "$base/$spam/release-virus"));
        self::assertSame(0, $notVirus->query('//form[@data-release-virus]')->length);

        // without the box ticked: refused, still held, mk-mail not asked
        $this->mail->calls = [];
        $refused = $this->browser($owner, 'POST', "$base/$virus/release");
        self::assertSame(303, $refused->status);
        self::assertSame(['held', []], [$this->db->value('SELECT state FROM mail_quarantine WHERE public_id = ?', [$virus]), $this->mail->calls]);
        // ticked: released
        $this->mail->calls = [];
        $this->mail->answers = [['status' => 200, 'body' => ['folder' => 'f-inbox', 'uid' => 4]]];
        $this->browser($owner, 'POST', "$base/$virus/release", ['confirm_virus' => '1']);
        self::assertSame('released', $this->db->value('SELECT state FROM mail_quarantine WHERE public_id = ?', [$virus]));
    }

    public function testTheTraceShowsTheScan(): void
    {
        [$tenant] = $this->seed();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/mail-traces";

        $trace = $this->dom($this->browser($owner, 'GET', "$base/tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.2"));
        self::assertSame(['Virus scan infected, ' . self::NAME . ' (ClamAV 1.5.5, signatures 28196), 23 ms, held in quarantine'],
            array_map(static fn (string $t): string => (string) preg_replace('/^\S+ /', '', $t), $this->texts($trace, '//*[@data-event="virus_verdict"]//summary')));
        self::assertSame(1, $trace->query('//*[@data-event="virus_verdict"][@data-bad]')->length);
        self::assertSame(['infected', self::NAME], [$trace->query('//*[@data-virus-scan]/@data-virus-scan')->item(0)?->nodeValue, $this->texts($trace, '//*[@data-virus-names]')[0] ?? null]);
        $clean = $this->dom($this->browser($owner, 'GET', "$base/tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1"));
        self::assertSame([0, 'clean'], [$clean->query('//*[@data-event="virus_verdict"][@data-bad]')->length, $clean->query('//*[@data-virus-scan]/@data-virus-scan')->item(0)?->nodeValue]);

        // the search: a badge on the row, and the filter
        $search = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame(1, $search->query('//*[@data-virus-found]')->length);
        self::assertContains('virus', array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($search->query('//select[@name="outcome"]/option/@value') ?: [])));
        $found = $this->dom($this->browser($owner, 'GET', $base, query: ['outcome' => 'virus']));
        self::assertSame(1, $found->query('//*[@data-virus-found]')->length);
        self::assertCount(1, iterator_to_array($found->query('//tbody/tr') ?: []));
    }

    public function testTheMailboxPageCountsSentViruses(): void
    {
        $tenant = $this->tenant('Acme');
        $this->mailbox($tenant);
        $mailbox = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['one@mail.example.com']);
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $page = "/tenants/{$tenant->publicId}/mailboxes/$mailbox";
        self::assertSame('0', $this->dom($this->browser($owner, 'GET', $page))->query('//*[@data-virus-outbound]/@data-virus-outbound')->item(0)?->nodeValue);

        $at = $this->services->clock()->now()->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d\TH:i:s\Z');
        $this->services->mailTrace()->ingest([
            (object) ['trace_id' => 'tr_BBCDEFGHIJKLMNOPQRSTUVWXYZ.1', 'seq' => 4, 'at' => $at, 'event' => 'virus_verdict', 'tenant' => $tenant->publicId, 'address' => 'one@mail.example.com',
                'data' => (object) ['scanner' => 'clamav', 'result' => 'infected', 'names' => [self::NAME], 'outcome' => 'reject', 'direction' => 'outbound']],
        ]);
        $x = $this->dom($this->browser($owner, 'GET', $page));
        self::assertSame('1', $x->query('//*[@data-virus-outbound]/@data-virus-outbound')->item(0)?->nodeValue);
        self::assertStringContainsString(self::NAME, $this->texts($x, '//*[@data-virus-outbound-message]')[0] ?? '');
        self::assertSame("/tenants/{$tenant->publicId}/mail-traces/tr_BBCDEFGHIJKLMNOPQRSTUVWXYZ.1", $x->query('//*[@data-virus-outbound-message]//a/@href')->item(0)?->nodeValue);
    }

    public function testThePlatformDashboardWarns(): void
    {
        $session = $this->operatorSession();
        $off = $this->dom($this->browser($session, 'GET', '/dashboard'));
        self::assertSame(['off', 'ok'], [$off->query('//*[@data-tile="scanner"]/@data-scanner-state')->item(0)?->nodeValue, $off->query('//*[@data-tile="scanner"]/@data-tone')->item(0)?->nodeValue]);

        $this->health->scannerOk(3 * 86400, ['scan_signatures_stale']);
        $stale = $this->dom($this->browser($session, 'GET', '/dashboard'));
        self::assertSame('bad', $stale->query('//*[@data-tile="scanner"]/@data-tone')->item(0)?->nodeValue);
        self::assertStringContainsString('ClamAV 1.5.5', $this->texts($stale, '//*[@data-scanner-engine]')[0] ?? '');
        self::assertSame(1, $stale->query('//*[@data-attention-item="scan_signatures_stale"] | //*[@data-attention="scan_signatures_stale"] | //*[@data-key="scan_signatures_stale"]')->length);

        $this->health->answer['virus_scanning'] = ['scanner' => 'clamav', 'state' => 'unreachable', 'unreachable_seconds' => 600, 'warnings' => ['scan_unreachable']];
        $away = $this->dom($this->browser($session, 'GET', '/dashboard'));
        self::assertSame(['unreachable', 'bad'], [$away->query('//*[@data-tile="scanner"]/@data-scanner-state')->item(0)?->nodeValue, $away->query('//*[@data-tile="scanner"]/@data-tone')->item(0)?->nodeValue]);
    }

    private function mailbox(Tenant $tenant): string
    {
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'mail.example.com', Actor::system());
        $directory->addMailbox($tenant, 'one@mail.example.com', 'mailkern-mailbox-password', Actor::system());
        return (string) $this->db->value('SELECT store_id FROM mailboxes WHERE address = ?', ['one@mail.example.com']);
    }

    /** @return array{0: Tenant, 1: string, 2: string} the tenant, a message held for spam and one held for a virus */
    private function seed(): array
    {
        $tenant = $this->tenant('Acme');
        $store = $this->mailbox($tenant);
        foreach ([1 => false, 2 => true] as $n => $virus) {
            $trace = "tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.$n";
            $this->services->mailTrace()->ingest([
                (object) ['trace_id' => $trace, 'seq' => 1, 'at' => "2026-12-07T10:0$n:00Z", 'event' => 'mail_from', 'address' => 'someone@sender.example', 'data' => (object) []],
                (object) ['trace_id' => $trace, 'seq' => 2, 'at' => "2026-12-07T10:0$n:00Z", 'event' => 'rcpt', 'address' => 'one@mail.example.com', 'data' => (object) ['code' => 250]],
                (object) ['trace_id' => $trace, 'seq' => 3, 'at' => "2026-12-07T10:0$n:01Z", 'event' => 'virus_verdict', 'data' => (object) ($virus
                    ? ['scanner' => 'clamav', 'engine' => 'ClamAV 1.5.5', 'signatures' => '28196', 'result' => 'infected', 'names' => [self::NAME], 'bytes' => 900, 'took_ms' => 23, 'outcome' => 'quarantine', 'direction' => 'inbound']
                    : ['scanner' => 'clamav', 'engine' => 'ClamAV 1.5.5', 'signatures' => '28196', 'result' => 'clean', 'bytes' => 900, 'took_ms' => 20, 'outcome' => 'accept', 'direction' => 'inbound'])],
                (object) ['trace_id' => $trace, 'seq' => 4, 'at' => "2026-12-07T10:0$n:01Z", 'event' => 'spam_verdict', 'data' => (object) ['score' => "1$n.0", 'outcome' => 'quarantine']],
                (object) ['trace_id' => $trace, 'seq' => (1 << 20) + 1, 'at' => "2026-12-07T10:0$n:02Z", 'event' => 'quarantined', 'tenant' => $tenant->publicId,
                    'data' => (object) (['mailbox' => $store, 'blob' => str_repeat((string) $n, 32), 'blob_size' => 100 * $n, 'verdict' => 'quarantine'] + ($virus ? ['reason' => 'virus', 'names' => [self::NAME]] : ['reason' => 'spam']))],
            ]);
        }
        $ids = array_map('strval', $this->db->column('SELECT public_id FROM mail_quarantine ORDER BY id'));
        return [$tenant, $ids[0], $ids[1]];
    }
}
