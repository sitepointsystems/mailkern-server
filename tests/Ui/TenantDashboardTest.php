<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeHeldMail;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Ui\TenantDashboard;
use Mailkern\Usage\UsageRecorder;

/**
 * The tenant dashboard's figures (work item #738): sending against the limit with 14 days of bars and the shares
 * of what became of the mail; the health of the domains and the SES connection with "Check now"; mailboxes and
 * the paused ones; quarantine; the last traces and audit entries; Get started for an empty tenant. Per role:
 * a viewer reads it without "Check now" (quarantine and traces included, #873). Empty and busy.
 */
final class TenantDashboardTest extends AppTestCase
{
    use SendingFixtures;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services->useHeldMail(new FakeHeldMail());
    }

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

    private function page(array $session, Tenant $tenant): \DOMXPath
    {
        $page = $this->browser($session, 'GET', "/tenants/{$tenant->publicId}");
        self::assertSame(200, $page->status, $page->body);
        return $this->dom($page);
    }

    public function testAnEmptyTenantGetsStartedWithEveryStepToDo(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));

        $x = $this->page($owner, $tenant);
        self::assertSame(['mail_domain', 'mailbox', 'api_key'], $this->values($x, '//*[@data-tile="get-started"]//*[@data-start-step]/@data-start-step'));
        self::assertSame(['no', 'no', 'no'], $this->values($x, '//*[@data-start-step]/@data-done'));
        self::assertSame(["/tenants/{$tenant->publicId}/mail-domains", "/tenants/{$tenant->publicId}/mailboxes", "/tenants/{$tenant->publicId}/api-keys"], $this->values($x, '//*[@data-start-step]/a/@href'));

        // Empty states, each with what comes next.
        self::assertSame(['0'], $this->texts($x, '//*[@data-tile-sent]'));
        self::assertSame(1, $x->query('//*[@data-sending-empty]')->length);
        self::assertSame(14, $x->query('//*[@data-sparkline]//*[local-name()="rect"]')->length);
        self::assertSame('No messages sent in the last 14 days.', $x->query('//*[@data-sparkline]//*[local-name()="svg"]/@aria-label')->item(0)?->nodeValue);
        self::assertSame(['—', '—', '—', '—'], $this->texts($x, '//*[@data-share-percent]'));
        self::assertStringContainsString('Nothing to check yet', $this->texts($x, '//*[@data-health-summary]')[0]);
        self::assertSame(['0'], $this->texts($x, '//*[@data-mailbox-count]'));
        self::assertSame(['0'], $this->texts($x, '//*[@data-quarantine-count]'));
        self::assertSame(0, $x->query('//*[@data-recent-traces]')->length);
        self::assertSame(0, $x->query('//main//form[@method="post"]')->length, 'A dashboard is read-only.');

        // One step done: it says so, and the checklist stays until all are.
        $this->key($tenant);
        $x = $this->page($owner, $tenant);
        self::assertSame(['no', 'no', 'yes'], $this->values($x, '//*[@data-start-step]/@data-done'));
    }

    public function testABusyTenantShowsItsFigures(): void
    {
        $tenant = $this->tenant('Acme');
        $this->clock->set(new \DateTimeImmutable('2026-12-10 09:00:00', new \DateTimeZone('UTC')));
        $this->readyToSend($tenant);
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'mail.example.com', Actor::system());
        $directory->addMailbox($tenant, 'one@mail.example.com', 'mailkern-mailbox-password', Actor::system());
        $directory->addMailbox($tenant, 'two@mail.example.com', 'mailkern-mailbox-password', Actor::system());
        $directory->addMailbox($tenant, 'three@mail.example.com', 'mailkern-mailbox-password', Actor::system());
        $this->db->execute("UPDATE mailboxes SET state = 'paused' WHERE address = ?", ['two@mail.example.com']);
        $this->db->execute('UPDATE mailboxes SET sending_paused_at = ?, sending_paused_reason = ? WHERE address = ?', ['2026-12-10 08:00:00', 'Its hourly limit three hours running.', 'three@mail.example.com']);
        $this->key($tenant);

        // Usage: three days in the range, one before it (not a bar).
        $recorder = $this->services->usageRecorder();
        foreach (['2026-11-20 10:00' => 999, '2026-11-28 10:00' => 100, '2026-12-05 10:00' => 300, '2026-12-10 08:00' => 50] as $at => $n) {
            $this->clock->set(new \DateTimeImmutable("$at:00", new \DateTimeZone('UTC')));
            $recorder->increment($tenant->id, UsageRecorder::ACCEPTED, $n);
            $recorder->increment($tenant->id, UsageRecorder::DELIVERED, $n - 10);
            $recorder->increment($tenant->id, UsageRecorder::BOUNCED, 8);
            $recorder->increment($tenant->id, UsageRecorder::COMPLAINED, 2);
        }
        $this->clock->set(new \DateTimeImmutable('2026-12-10 09:00:00', new \DateTimeZone('UTC')));

        // Mail traces: one quarantined (held), one tagged, one refused.
        $store = (string) $this->db->value('SELECT store_id FROM mailboxes WHERE address = ?', ['one@mail.example.com']);
        $events = [];
        foreach (['1' => 'quarantine', '2' => 'tag', '3' => 'reject'] as $n => $outcome) {
            $trace = "tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.$n";
            $events[] = (object) ['trace_id' => $trace, 'seq' => 1, 'at' => "2026-12-10T08:0$n:00Z", 'event' => 'mail_from', 'address' => "sender$n@example.net", 'data' => (object) []];
            $events[] = (object) ['trace_id' => $trace, 'seq' => 2, 'at' => "2026-12-10T08:0$n:00Z", 'event' => 'rcpt', 'address' => 'one@mail.example.com', 'data' => (object) ['code' => 250]];
            $events[] = (object) ['trace_id' => $trace, 'seq' => 3, 'at' => "2026-12-10T08:0$n:01Z", 'event' => 'spam_verdict', 'data' => (object) ['score' => '12.0', 'outcome' => $outcome]];
            if ($outcome === 'quarantine') {
                $events[] = (object) ['trace_id' => $trace, 'seq' => (1 << 20) + 1, 'at' => "2026-12-10T08:0$n:02Z", 'event' => 'quarantined', 'tenant' => $tenant->publicId,
                    'data' => (object) ['mailbox' => $store, 'blob' => str_repeat('a', 32), 'blob_size' => 100, 'verdict' => 'quarantine']];
            }
            if ($outcome === 'reject') {
                $events[] = (object) ['trace_id' => $trace, 'seq' => 4, 'at' => "2026-12-10T08:0$n:02Z", 'event' => 'rejected', 'data' => (object) ['code' => 550]];
            }
        }
        $this->services->mailTrace()->ingest($events);

        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $x = $this->page($owner, $tenant);

        // Set up: no checklist.
        self::assertSame(0, $x->query('//*[@data-tile="get-started"]')->length);

        // Sending: today, 14 bars ending today, the day before the range left out.
        self::assertSame(['50'], $this->texts($x, '//*[@data-tile-sent]'));
        $days = $this->values($x, '//*[@data-sparkline]//*[local-name()="rect"]/@data-day');
        self::assertCount(14, $days);
        self::assertSame(['2026-11-27', '2026-12-10'], [$days[0], $days[13]]);
        $counts = array_combine($days, $this->values($x, '//*[@data-sparkline]//*[local-name()="rect"]/@data-count'));
        self::assertSame(['100', '300', '50', '0'], [$counts['2026-11-28'], $counts['2026-12-05'], $counts['2026-12-10'], $counts['2026-12-01']]);
        self::assertStringContainsString('450 in all, at most 300 in a day', (string) $x->query('//*[@data-sparkline]//*[local-name()="svg"]/@aria-label')->item(0)?->nodeValue);
        // 420 delivered, 24 bounced, 6 complained of 450.
        self::assertSame(['93 %', '5.3 %', '1.3 %', '0 %'], $this->texts($x, '//*[@data-share-percent]'));
        self::assertSame(['420', '24', '6', '0'], $this->texts($x, '//*[@data-share-count]'));
        self::assertSame(0, $x->query('//*[@data-sending-empty]')->length);

        // Health: the mail domain is not checked yet and comes before the verified ones, with Check now for the owner.
        $health = $this->values($x, '//*[@data-health-item]/@data-health-item');
        self::assertContains('Mail domain', $health);
        self::assertContains('Sending domain', $health);
        self::assertContains('SES connection', $health);
        $first = $x->query('//*[@data-health-item]')->item(0);
        self::assertNotSame('ok', $first?->attributes?->getNamedItem('data-tone')?->nodeValue, 'what needs a look comes first');
        $checks = $this->values($x, '//*[@data-check-now]/@data-modal-url');
        self::assertNotSame([], $checks);
        foreach ($checks as $url) {
            self::assertMatchesRegularExpression('#^/tenants/' . $tenant->publicId . '/(mail-domains|domains|ses-connections)/[a-z]+_[0-9A-Z]{26}/check$#', $url);
            self::assertSame(200, $this->browser($owner, 'GET', $url)->status, 'the dialog opens');
        }
        self::assertStringContainsString('need', $this->texts($x, '//*[@data-health-summary]')[0]);

        // Mailboxes: three, one paused, one paused for sending with its reason.
        self::assertSame(['3'], $this->texts($x, '//*[@data-mailbox-count]'));
        self::assertSame('1', $x->query('//*[@data-mailboxes-paused]/@data-mailboxes-paused')->item(0)?->nodeValue);
        self::assertSame('1', $x->query('//*[@data-mailboxes-sending-paused]/@data-mailboxes-sending-paused')->item(0)?->nodeValue);
        self::assertStringContainsString('three@mail.example.com: Its hourly limit three hours running.', $this->texts($x, '//*[@data-tile="mailboxes"]')[0]);

        // Quarantine: one held, linked.
        self::assertSame(['1'], $this->texts($x, '//*[@data-quarantine-count]'));
        self::assertSame("/tenants/{$tenant->publicId}/quarantine", $x->query('//a[@data-tile="quarantine"]/@href')->item(0)?->nodeValue);

        // The last traces, newest first, with their outcome in words next to the dot.
        self::assertSame(['rejected', 'tag', 'quarantine'], $this->values($x, '//*[@data-recent-traces]//*[@data-outcome]/@data-outcome'));
        self::assertSame(['Rejected', 'Tagged as spam', 'Quarantined'], $this->texts($x, '//*[@data-recent-traces]//*[@data-outcome]'));
        self::assertSame("/tenants/{$tenant->publicId}/mail-traces/tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.3", $x->query('//*[@data-recent-traces]//a/@href')->item(0)?->nodeValue);

        // The last ten audit entries, each linked.
        $audit = $this->values($x, '//*[@data-recent-audit]//a/@href');
        self::assertNotSame([], $audit);
        self::assertLessThanOrEqual(10, count($audit));
        foreach ($audit as $href) {
            self::assertStringStartsWith("/tenants/{$tenant->publicId}/audit/aud_", $href);
        }
    }

    public function testAViewerReadsWithoutCheckNowOrTheOwnersParts(): void
    {
        $tenant = $this->tenant('Acme');
        $this->readyToSend($tenant);
        $this->services->mailDirectory()->addDomain($tenant, 'mail.example.com', Actor::system());
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));

        $x = $this->page($viewer, $tenant);
        self::assertSame(1, $x->query('//*[@data-tile="sending"]')->length);
        self::assertSame(1, $x->query('//*[@data-tile="health"]')->length);
        self::assertSame(1, $x->query('//*[@data-tile="mailboxes"]')->length);
        self::assertSame(0, $x->query('//*[@data-check-now]')->length, 'a viewer changes nothing');
        self::assertSame(2, $x->query('//*[@data-tile="quarantine"] | //*[@data-tile="traces"]')->length, 'a viewer reads the quarantine and the traces too (#873)');
        self::assertSame(0, $x->query('//main//form[@method="post"]')->length);

        // An operator sees everything, Check now too.
        $op = $this->page($this->operatorSession(), $tenant);
        self::assertSame(1, $op->query('//*[@data-tile="quarantine"]')->length);
        self::assertNotSame(0, $op->query('//*[@data-check-now]')->length);
    }

    public function testTheBarsScaleToTheBusiestDayAndMarkDaysNoLongerKept(): void
    {
        $bars = TenantDashboard::bars(['2026-12-01' => null, '2026-12-02' => 0, '2026-12-03' => 1, '2026-12-04' => 1000]);
        self::assertSame([0.0, 0.0, 2.0, 36.0], array_column($bars['days'], 'height'), 'the busiest day fills the box; a day with any mail shows');
        self::assertSame([1, 11, 21, 31], array_column($bars['days'], 'x'));
        self::assertSame(40, $bars['width']);
        self::assertSame(1001, $bars['total']);
        self::assertSame('Messages sent per day, the last 4 days: 1,001 in all, at most 1,000 in a day.', $bars['label']);
        self::assertSame('No messages sent in the last 2 days.', TenantDashboard::bars(['a' => 0, 'b' => null])['label']);
        self::assertSame(['1 Dec', '4 Dec'], [$bars['days'][0]['short'], $bars['days'][3]['short']]);
        self::assertSame(['0', '< 0.1', '0.1', '5.3', '9.9', '10', '96', '100'], array_map(TenantDashboard::percent(...), [0.0, 0.04, 0.1, 5.33, 9.94, 9.96, 95.5, 100.0]));
    }
}
