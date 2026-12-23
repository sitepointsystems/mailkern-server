<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Fakes\FakeSns;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FeedbackFixtures;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Ui\PlatformDashboard;
use Mailkern\Usage\UsageRecorder;

/**
 * The platform dashboard's figures (work item #739): tenants by status; messages today and over 14 days with
 * bars and shares; tenants near their daily limit; tenants with a failing domain or connection; the time since
 * the last feedback event; open items worth a look. Empty and busy, each tile linked to its page.
 */
final class PlatformDashboardTest extends AppTestCase
{
    use SendingFixtures;
    use FeedbackFixtures;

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

    private function page(): \DOMXPath
    {
        $page = $this->browser($this->operatorSession(), 'GET', '/dashboard');
        self::assertSame(200, $page->status, $page->body);
        return $this->dom($page);
    }

    private function at(string $when): void
    {
        $this->clock->set(new \DateTimeImmutable($when, new \DateTimeZone('UTC')));
    }

    /** An erasure from mk-mail's store that waits over an hour is worth a look (#1571); a younger one is not. */
    public function testALateMailStoreErasureIsWorthALook(): void
    {
        $this->at('2026-12-10 09:00:00');
        $insert = 'INSERT INTO mail_store_erasures (public_id, tenant_store_id, kind, target_public_id, requested_at, next_attempt_at) VALUES (?, ?, ?, ?, ?, ?)';
        $this->db->execute($insert, ['era_01M8XWD5G00000000000000001', '0b0c7a5e-0000-4000-8000-000000000001', 'tenant', 'ten_01M8XWD5G00000000000000001', '2026-12-10 08:30:00.000', '2026-12-10 09:30:00.000']);
        self::assertSame(1, $this->page()->query('//*[@data-attention-empty]')->length, 'half an hour is not late');

        $this->at('2026-12-10 09:31:00');
        $x = $this->page();
        self::assertSame(['erasures_late'], $this->values($x, '//*[@data-attention-item="erasures_late"]/@data-attention-item'));
        self::assertStringContainsString('1 erasure from the mail server has waited over an hour', $this->texts($x, '//*[@data-attention-item="erasures_late"]')[0]);
    }

    public function testAnEmptyPlatformSaysSoWithTheNextStep(): void
    {
        $this->at('2026-12-10 09:00:00');
        $x = $this->page();

        // the virus scanner's tile (V5): no mail server here, so its state is not known
        self::assertSame(['attention', 'tenants', 'sending', 'limits', 'health', 'feedback', 'scanner'], $this->values($x, '//*[@data-dashboard="platform"]/*/@data-tile'));
        self::assertSame(1, $x->query('//*[@data-attention-empty]')->length);
        self::assertSame(['0', '0', '0'], $this->texts($x, '//*[@data-tenant-count]//dd'));
        self::assertStringContainsString('Create the first one', $this->texts($x, '//*[@data-tile="tenants"]')[0]);
        self::assertSame(['0'], $this->texts($x, '//*[@data-platform-today]'));
        self::assertSame(14, $x->query('//*[@data-sparkline]//*[local-name()="rect"]')->length);
        self::assertSame(1, $x->query('//*[@data-sending-empty]')->length);
        self::assertSame(['—', '—', '—'], $this->texts($x, '//*[@data-share-percent]'));
        self::assertStringContainsString('No active tenant has a daily limit', $this->texts($x, '//*[@data-limits-summary]')[0]);
        self::assertStringContainsString('No tenant has a failing', $this->texts($x, '//*[@data-health-summary]')[0]);
        self::assertSame(['Never'], $this->texts($x, '//*[@data-feedback-ago]'));
        self::assertSame('ok', $x->query('//*[@data-tile="feedback"]/@data-tone')->item(0)?->nodeValue, 'no mail, so no feedback is expected');
        self::assertSame(0, $x->query('//main//form[@method="post"]')->length, 'a dashboard is read-only');
        self::assertSame(['/users', '/audit'], $this->values($x, '//*[@data-platform-links]/a/@href'));
    }

    public function testABusyPlatformShowsItsFigures(): void
    {
        $this->at('2026-12-10 08:00:00');
        $busy = $this->tenant('Busy');
        $setup = $this->readyToSend($busy);
        $quiet = $this->tenant('Quiet');
        $suspended = $this->tenant('Paused tenant');
        $gone = $this->tenant('Gone');
        $system = Actor::system();
        $tenants = $this->services->tenantService();
        $tenants->update($system, $suspended->publicId, $tenants->get($system, $suspended->publicId)->version, ['status' => 'suspended']);
        $tenants->delete($system, $gone->publicId);
        $tenants->update($system, $busy->publicId, $tenants->get($system, $busy->publicId)->version, ['limits' => ['daily_messages' => 100]]);
        $tenants->update($system, $quiet->publicId, $tenants->get($system, $quiet->publicId)->version, ['limits' => ['daily_messages' => 1000]]);

        // Mail: 90 of Busy's 100 today, more on earlier days; Quiet sent 10 today.
        $recorder = $this->services->usageRecorder();
        foreach (['2026-11-20 10:00' => 999, '2026-12-01 10:00' => 200, '2026-12-10 07:00' => 90] as $when => $n) {
            $this->at("$when:00");
            $recorder->increment($busy->id, UsageRecorder::ACCEPTED, $n);
            $recorder->increment($busy->id, UsageRecorder::DELIVERED, $n - 5);
            $recorder->increment($busy->id, UsageRecorder::BOUNCED, 4);
            $recorder->increment($busy->id, UsageRecorder::COMPLAINED, 1);
        }
        $recorder->increment($quiet->id, UsageRecorder::ACCEPTED, 10);

        // Busy's sending domain fails DNS; an open notice for Busy.
        $this->db->execute("UPDATE sending_domains SET state = 'failing' WHERE tenant_id = ?", [$busy->id]);
        $owner = $this->member($busy, 'owner', 'owner@example.com');
        $endpoint = $this->services->webhookService()->create($this->actorFor($owner), $busy->publicId, ['url' => 'http://127.0.0.1:9/mailkern', 'description' => 'Orders', 'event_types' => ['*']])['endpoint'];
        $this->services->noticeService()->endpointDisabled($endpoint, 'Disabled after 50 consecutive failed deliveries.');

        // Two feedback events: one matched nothing, one failed; the newest arrived at 08:00.
        $this->useFakeSns();
        $this->at('2026-12-10 07:30:00');
        $this->feedback($setup['connection_id'], FakeSns::sesEvent('Delivery', 'mailkern-unknown-ses-1', null, 'other@example.org'));
        $this->at('2026-12-10 08:00:00');
        $this->feedback($setup['connection_id'], FakeSns::sesEvent('Delivery', 'mailkern-unknown-ses-2', null, 'other@example.org'));
        $failed = (string) $this->db->value('SELECT public_id FROM provider_raw_events ORDER BY public_id DESC LIMIT 1');
        $this->db->execute("UPDATE provider_raw_events SET state = 'failed' WHERE public_id = ?", [$failed]);

        $this->at('2026-12-10 09:00:00');
        $x = $this->page();

        // Tenants by status, each linked to its list.
        self::assertSame(['2', '1', '1'], $this->texts($x, '//*[@data-tenant-count]//dd'));
        self::assertSame('/tenants?state=deleted', $x->query('//*[@data-tenant-count="deleted"]//a/@href')->item(0)?->nodeValue);

        // Messages: today across tenants, 14 bars ending today, the day before the range left out.
        self::assertSame(['100'], $this->texts($x, '//*[@data-platform-today]'));
        self::assertSame(['300'], $this->texts($x, '//*[@data-platform-14]'));
        $days = $this->values($x, '//*[@data-sparkline]//*[local-name()="rect"]/@data-day');
        self::assertSame(['2026-11-27', '2026-12-10'], [$days[0], $days[13]]);
        $counts = array_combine($days, $this->values($x, '//*[@data-sparkline]//*[local-name()="rect"]/@data-count'));
        self::assertSame(['200', '100', '0'], [$counts['2026-12-01'], $counts['2026-12-10'], $counts['2026-12-05']]);
        // 280 delivered, 8 bounced, 2 complained of 300.
        self::assertSame(['93 %', '2.7 %', '0.7 %'], $this->texts($x, '//*[@data-share-percent]'));

        // Near the limit: Busy at 90 %, Quiet at 1 % is not.
        self::assertSame([$busy->publicId], $this->values($x, '//*[@data-limit-tenant]/@data-limit-tenant'));
        self::assertSame(['90 %'], $this->texts($x, '//*[@data-limit-percent]'));
        self::assertSame("/tenants/{$busy->publicId}/usage", $x->query('//*[@data-limit-tenant]//a/@href')->item(0)?->nodeValue);

        // Failing: Busy's sending domain, linked to it.
        self::assertSame([$busy->publicId], $this->values($x, '//*[@data-health-tenant]/@data-health-tenant'));
        self::assertSame(['Sending domain'], $this->values($x, '//*[@data-health-item]/@data-health-item'));
        self::assertMatchesRegularExpression("#^/tenants/{$busy->publicId}/domains/[a-z]+_[0-9A-Z]{26}$#", (string) $x->query('//*[@data-health-item]//a/@href')->item(0)?->nodeValue);

        // Feedback: the last event an hour ago, fine while mail goes out.
        self::assertSame(['1 hour ago'], $this->texts($x, '//*[@data-feedback-ago]'));
        self::assertSame('ok', $x->query('//*[@data-tile="feedback"]/@data-tone')->item(0)?->nodeValue);

        // Worth a look, worst first, each linked.
        self::assertSame(['events_failed', 'failing', 'events_unmatched', 'notices'], $this->values($x, '//*[@data-attention-item]/@data-attention-item'));
        self::assertSame(['/raw-events?state=failed', '#dash-health', '/raw-events?state=unmatched', "/tenants/{$busy->publicId}"], $this->values($x, '//*[@data-attention-item]/a/@href'));
        self::assertStringContainsString('1 open notice for Busy', $this->texts($x, '//*[@data-attention-item="notices"]')[0]);

        // Two days later with mail still going out today and yesterday: the pipeline is silent.
        $this->at('2026-12-11 06:00:00');
        $recorder->increment($busy->id, UsageRecorder::ACCEPTED, 5);
        $this->at('2026-12-11 12:00:00');
        $later = $this->page();
        self::assertSame('bad', $later->query('//*[@data-tile="feedback"]/@data-tone')->item(0)?->nodeValue);
        self::assertSame(['28 hours ago'], $this->texts($later, '//*[@data-feedback-ago]'));
        self::assertSame('feedback', $later->query('//*[@data-attention-item]/@data-attention-item')->item(0)?->nodeValue);
    }

    public function testMailHeldByALimitIsWorthALook(): void
    {
        $this->at('2026-12-10 09:00:00');
        $tenant = $this->tenant('Full');
        $tenants = $this->services->tenantService();
        $tenants->update(Actor::system(), $tenant->publicId, 1, ['limits' => ['daily_messages' => 10]]);
        $this->services->usageRecorder()->increment($tenant->id, UsageRecorder::ACCEPTED, 12);

        $x = $this->page();
        self::assertSame(['100 %'], $this->texts($x, '//*[@data-limit-percent]'));
        self::assertSame('bad', $x->query('//*[@data-limit-tenant]/@data-tone')->item(0)?->nodeValue);
    }

    /**
     * #961: the tenant-by-tenant checks are kept for a minute and shown with their age; after the minute, or when the
     * tenant list changes, they are read again. What is not tenant by tenant is read at every load.
     */
    public function testTheTenantScanIsKeptForAMinute(): void
    {
        $this->at('2026-12-10 09:00:00');
        $acme = $this->tenant('Acme');
        $tenants = $this->services->tenantService();
        $tenants->update(Actor::system(), $acme->publicId, 1, ['limits' => ['daily_messages' => 10]]);
        $session = $this->operatorSession();
        $load = function () use ($session): \DOMXPath {
            $page = $this->browser($session, 'GET', '/dashboard');
            self::assertSame(200, $page->status, $page->body);
            return $this->dom($page);
        };
        $x = $load();
        self::assertSame(0, $x->query('//*[@data-scan-age]')->length, 'read for this page');
        self::assertSame([], $this->values($x, '//*[@data-limit-tenant]/@data-limit-tenant'));

        // Within the minute: Acme passes its limit and gets an open notice, which the kept scan does not show yet;
        // the mail sent today, which is not tenant by tenant, is new.
        $this->services->usageRecorder()->increment($acme->id, UsageRecorder::ACCEPTED, 12);
        $this->services->noticeService()->endpointDisabled(
            $this->services->webhookService()->create($this->actorFor($this->member($acme, 'owner', 'owner@example.com')), $acme->publicId, ['url' => 'http://127.0.0.1:9/mailkern', 'description' => 'Orders', 'event_types' => ['*']])['endpoint'],
            'Disabled after 50 consecutive failed deliveries.',
        );
        $this->at('2026-12-10 09:00:40');
        $x = $load();
        self::assertSame(['40'], $this->values($x, '//*[@data-scan-age]/@data-scan-age'));
        self::assertStringContainsString('as of 40 seconds ago', $this->texts($x, '//*[@data-scan-age]')[0]);
        self::assertSame([], $this->values($x, '//*[@data-limit-tenant]/@data-limit-tenant'));
        self::assertSame([], $this->values($x, '//*[@data-attention-item="notices"]/@data-attention-item'));
        self::assertSame(['12'], $this->texts($x, '//*[@data-platform-today]'));

        // After the minute it is read again.
        $this->at('2026-12-10 09:01:00');
        $x = $load();
        self::assertSame(0, $x->query('//*[@data-scan-age]')->length);
        self::assertSame([$acme->publicId], $this->values($x, '//*[@data-limit-tenant]/@data-limit-tenant'));
        self::assertSame(['notices'], $this->values($x, '//*[@data-attention-item="notices"]/@data-attention-item'));

        // A tenant created within the minute starts a new scan at once.
        $this->at('2026-12-10 09:01:10');
        self::assertSame(['10'], $this->values($load(), '//*[@data-scan-age]/@data-scan-age'));
        $beta = $this->tenant('Beta');
        $tenants->update(Actor::system(), $beta->publicId, 1, ['limits' => ['daily_messages' => 1]]);
        $this->services->usageRecorder()->increment($beta->id, UsageRecorder::ACCEPTED, 1);
        $this->at('2026-12-10 09:01:20');
        $x = $load();
        self::assertSame(0, $x->query('//*[@data-scan-age]')->length);
        self::assertSame([$acme->publicId, $beta->publicId], $this->values($x, '//*[@data-limit-tenant]/@data-limit-tenant'));

        // Another operator does not see this operator's scan.
        $other = $this->browser($this->operatorSession(), 'GET', '/dashboard');
        self::assertSame(0, $this->dom($other)->query('//*[@data-scan-age]')->length);
    }

    public function testAMemberCannotOpenIt(): void
    {
        $tenant = $this->tenant('Acme');
        $member = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        self::assertSame(303, $this->browser($member, 'GET', '/dashboard')->status);
    }

    public function testDurationsInWords(): void
    {
        self::assertSame(['just now', '1 minute ago', '59 minutes ago', '1 hour ago', '47 hours ago', '2 days ago'], array_map(PlatformDashboard::ago(...), [5, 60, 3599, 3600, 47 * 3600, 2 * 86400]));
    }
}
