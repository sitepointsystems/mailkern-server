<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Tenancy\SendingPolicy;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Usage\UsageRecorder;

/**
 * The usage pages (slice 10): the tenant's Usage tab (today against the daily limit, the range's totals and a
 * row per day), the operators' page of every tenant, the sidebar usage box on a tenant's pages, the daily limit
 * on the tenant's edit form, and messages held by the limit said on the Messages list.
 */
final class UsagePagesTest extends AppTestCase
{
    use SendingFixtures;

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    private function limitTo(string $tenantPublicId, ?int $limit): void
    {
        $op = $this->operatorActor();
        $tenant = $this->services->tenantService()->get($op, $tenantPublicId);
        $this->services->tenantService()->update($op, $tenantPublicId, $tenant->version, ['limits' => ['daily_messages' => $limit]]);
    }

    public function testAnOperatorSetsTheDailyLimitOnTheTenantsForm(): void
    {
        $tenant = $this->tenant('Acme');
        $op = $this->operatorSession();
        $form = $this->dom($this->browser($op, 'GET', "/tenants/{$tenant->publicId}/edit"));
        self::assertSame('', $form->query('//input[@name="daily_messages"]/@value')->item(0)?->nodeValue, 'no limit yet');
        self::assertSame('number', $form->query('//input[@name="daily_messages"]/@type')->item(0)?->nodeValue);

        $refused = $this->browser($op, 'POST', "/tenants/{$tenant->publicId}", ['_version' => '1', 'name' => 'Acme', 'status' => 'active', 'daily_messages' => '0']);
        self::assertSame(422, $refused->status);
        self::assertNotSame('', trim((string) $this->dom($refused)->query('//*[@data-error-for="daily_messages"]')->item(0)?->textContent));

        $saved = $this->browser($op, 'POST', "/tenants/{$tenant->publicId}", ['_version' => '1', 'name' => 'Acme', 'status' => 'active', 'daily_messages' => '2,500']);
        self::assertSame(303, $saved->status, $saved->body);
        self::assertSame(['daily_messages' => 2500, 'quarantine_bytes' => null, 'mail_storage_bytes' => null, 'mail_storage_messages' => null], json_decode((string) $this->db->value('SELECT limits FROM tenants WHERE id = ?', [$tenant->id]), true));
        $again = $this->dom($this->browser($op, 'GET', "/tenants/{$tenant->publicId}/edit"));
        self::assertSame('2500', $again->query('//input[@name="daily_messages"]/@value')->item(0)?->nodeValue);

        // Emptied: no limit.
        self::assertSame(303, $this->browser($op, 'POST', "/tenants/{$tenant->publicId}", ['_version' => '2', 'name' => 'Acme', 'status' => 'active', 'daily_messages' => ''])->status);
        self::assertNull($this->services->tenantService()->get($this->operatorActor(), $tenant->publicId)->dailyMessageLimit());
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'tenant.updated' AND detail LIKE '%daily_messages%2500%'"), 'the change is audited');
    }

    public function testTheUsageTabShowsTodayTheTotalsAndEveryDay(): void
    {
        $tenant = $this->tenant('Acme');
        $recorder = $this->services->usageRecorder();
        $this->clock->set(new \DateTimeImmutable('2026-12-01 10:00:00', new \DateTimeZone('UTC')));
        $recorder->increment($tenant->id, UsageRecorder::API_REQUESTS, 12);
        $this->clock->set(new \DateTimeImmutable('2026-12-03 12:00:00', new \DateTimeZone('UTC')));
        $recorder->increment($tenant->id, UsageRecorder::ACCEPTED, 1500);
        $recorder->increment($tenant->id, UsageRecorder::DELIVERED, 1490);
        $this->limitTo($tenant->publicId, 2000);
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));

        $page = $this->browser($viewer, 'GET', "/tenants/{$tenant->publicId}/usage");
        self::assertSame(200, $page->status, $page->body);
        $x = $this->dom($page);
        self::assertSame(['Usage'], $this->texts($x, '//*[@data-tenant-tabs]/a[@aria-current="page"]'));
        self::assertSame(['1,500'], $this->texts($x, '//*[@data-today-sent]'));
        self::assertSame(['2,000'], $this->texts($x, '//*[@data-today-limit]'));
        self::assertSame(['500'], $this->texts($x, '//*[@data-today-remaining]'));
        self::assertSame(0, $x->query('//*[@data-edit-limit]')->length, 'members read the limit; operators set it');
        self::assertSame(UsageRecorder::METRICS, array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($x->query('//*[@data-totals]/*/@data-total'))));
        self::assertSame(['Accepted by SES 1,500'], $this->texts($x, '//*[@data-total="messages_accepted"]'));
        self::assertStringStartsWith('SMTP messages 0', $this->texts($x, '//*[@data-total="smtp_messages"]')[0]);
        self::assertSame(30, $x->query('//tr[@data-day]')->length, 'every day of the default range, used or not');
        self::assertSame(['1,500'], $this->texts($x, '//tr[@data-day="2026-12-03"]/td[@data-metric="messages_accepted"]'));
        self::assertSame(['12'], $this->texts($x, '//tr[@data-day="2026-12-01"]/td[@data-metric="api_requests"]'));
        self::assertSame(['0'], $this->texts($x, '//tr[@data-day="2026-12-02"]/td[@data-metric="api_requests"]'));

        // The sidebar box, on this page and the tenant's others.
        foreach (["/tenants/{$tenant->publicId}/usage", "/tenants/{$tenant->publicId}/messages", "/tenants/{$tenant->publicId}/api-keys"] as $path) {
            $box = $this->dom($this->browser($viewer, 'GET', $path));
            self::assertSame(['1,500 of 2,000'], $this->texts($box, '//*[@data-usage-sent]'), $path);
            self::assertSame('75', $box->query('//*[@data-usage-box]//*[@role="progressbar"]/@aria-valuenow')->item(0)?->nodeValue, $path);
        }
        self::assertSame(0, $this->dom($this->browser($viewer, 'GET', '/profile'))->query('//*[@data-usage-box]')->length, 'only on a tenant\'s pages');

        // A range: from and to, and a refused one explained.
        $range = $this->dom($this->browser($viewer, 'GET', "/tenants/{$tenant->publicId}/usage", [], ['from' => '2026-12-01', 'to' => '2026-12-02']));
        self::assertSame(['2026-12-02', '2026-12-01'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($range->query('//tr/@data-day'))));
        self::assertSame(['API requests 12'], $this->texts($range, '//*[@data-total="api_requests"]'));
        $bad = $this->browser($viewer, 'GET', "/tenants/{$tenant->publicId}/usage", [], ['from' => '2026-12-09', 'to' => '2026-12-01']);
        self::assertSame(200, $bad->status);
        self::assertStringContainsString('The first day (From) must be on or before the last day (To).', $this->texts($this->dom($bad), '//*[@data-range-error]')[0]);

        // Operators get the link to change the limit.
        $opPage = $this->dom($this->browser($this->operatorSession(), 'GET', "/tenants/{$tenant->publicId}/usage"));
        self::assertSame("/tenants/{$tenant->publicId}/edit", $opPage->query('//*[@data-edit-limit]/@href')->item(0)?->nodeValue);
    }

    public function testMessagesHeldByTheLimitAreShownWithTheReason(): void
    {
        $tenant = $this->tenant('Acme');
        $this->readyToSend($tenant);
        $this->limitTo($tenant->publicId, 1);
        $owner = $this->member($tenant, 'owner', 'owner@example.com');
        $actor = $this->actorFor($owner);
        $this->tick();
        $first = $this->sendAs($actor, $tenant, ['to' => ['one@example.org']])['messages'][0]->publicId;
        $this->tick();
        $held = $this->sendAs($actor, $tenant, ['to' => ['two@example.org']])['messages'][0]->publicId;
        $this->aws->expect(SesApi::SES, 'SendEmail', ['MessageId' => RecordingSesClient::messageId(3001)]);
        $this->services->dispatcher()->dispatch($this->messageId($first), 'mailkern-test-worker');
        $this->services->dispatcher()->dispatch($this->messageId($held), 'mailkern-test-worker');
        self::assertStringStartsWith(SendingPolicy::DAILY_LIMIT_HELD, (string) $this->messageRow($held)['last_error']);
        $session = $this->signIn($owner);

        $usage = $this->dom($this->browser($session, 'GET', "/tenants/{$tenant->publicId}/usage"));
        self::assertSame(['1'], $this->texts($usage, '//*[@data-today-held]'));
        self::assertStringContainsString('The daily limit is reached', $this->texts($usage, '//*[@data-held-reason]')[0]);
        self::assertSame(["/tenants/{$tenant->publicId}/messages?message_state=queued"], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($usage->query('//*[@data-today]//a/@href'))));
        self::assertSame(['1 waiting for the limit'], $this->texts($usage, '//*[@data-usage-held]'));

        $list = $this->dom($this->browser($session, 'GET', "/tenants/{$tenant->publicId}/messages"));
        self::assertSame(['Waiting for the daily limit'], $this->texts($list, "//tr[@data-row='{$held}']//*[@data-note]"));
    }

    public function testOperatorsSeeEveryTenantAndMembersAreSentToTheirTab(): void
    {
        $a = $this->tenant('Alpha');
        $b = $this->tenant('Beta');
        $this->services->usageRecorder()->increment($a->id, UsageRecorder::ACCEPTED, 3);
        $this->services->usageRecorder()->increment($b->id, UsageRecorder::API_REQUESTS, 4);
        $op = $this->operatorSession();

        $page = $this->browser($op, 'GET', '/usage');
        self::assertSame(200, $page->status, $page->body);
        $x = $this->dom($page);
        self::assertSame(['Usage'], $this->texts($x, '//nav[@aria-label="Main"]//a[contains(@class, "nav-link-active")]'));
        $tenants = array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($x->query('//tr/@data-tenant')));
        sort($tenants);
        $expected = [$a->publicId, $b->publicId];
        sort($expected);
        self::assertSame($expected, $tenants);
        self::assertSame(['3'], $this->texts($x, "//tr[@data-tenant='{$a->publicId}']/td[@data-metric='messages_accepted']"));
        self::assertSame(['Accepted by SES 3'], $this->texts($x, '//*[@data-total="messages_accepted"]'));
        self::assertSame(0, $x->query('//*[@data-usage-box]')->length, 'not one tenant\'s page');

        $member = $this->signIn($this->member($a, 'owner', 'owner@example.com'));
        self::assertSame(403, $this->browser($member, 'GET', '/usage')->status);
        $nav = $this->dom($this->browser($member, 'GET', "/tenants/{$a->publicId}/usage"));
        self::assertSame([], $this->texts($nav, '//nav[@aria-label="Main"]/a[@href="/usage"]'));
    }
}
