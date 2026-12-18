<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Support\AppTestCase;

/**
 * Work item #345 in the UI: the tenant forms take *Keep audit events (days)* and *Keep daily usage counts
 * (days)*, and the usage pages show only the retained window, say from when, and make up no zero rows for the
 * days that are gone. The clock stands at 2026-12-03 12:00 UTC.
 */
final class AuditUsageRetentionPagesTest extends AppTestCase
{
    public function testAnOperatorSetsBothPeriodsOnTheTenantsForm(): void
    {
        $tenant = $this->tenant('mailkern-acme');
        $op = $this->operatorSession();
        $form = $this->dom($this->browser($op, 'GET', "/tenants/{$tenant->publicId}/edit"));
        foreach (['audit_days', 'usage_days'] as $name) {
            self::assertSame('number', $form->query("//input[@name='$name']/@type")->item(0)?->nodeValue, $name);
            self::assertSame('', $form->query("//input[@name='$name']/@value")->item(0)?->nodeValue, "$name: not set");
        }
        $text = (string) preg_replace('/\s+/', ' ', (string) $form->query('//main')->item(0)?->textContent);
        self::assertStringContainsString('30 to 3,650 days. Leave empty for Mailkern\'s default (30 days).', $text);

        $fields = ['_version' => '1', 'name' => 'mailkern-acme', 'status' => 'active', 'daily_messages' => '', 'message_bodies_days' => '', 'ledger_days' => '', 'bounce_days' => '', 'within_days' => ''];
        $refused = $this->browser($op, 'POST', "/tenants/{$tenant->publicId}", $fields + ['audit_days' => '7', 'usage_days' => '']);
        self::assertSame(422, $refused->status);
        self::assertSame('Audit days must be at least 30.', trim((string) $this->dom($refused)->query('//*[@data-error-for="audit_days"]')->item(0)?->textContent));

        $saved = $this->browser($op, 'POST', "/tenants/{$tenant->publicId}", $fields + ['audit_days' => '365', 'usage_days' => '90']);
        self::assertSame(303, $saved->status, $saved->body);
        $retention = json_decode((string) $this->db->value('SELECT retention FROM tenants WHERE id = ?', [$tenant->id]), true);
        self::assertSame([365, 90], [$retention['audit_days'], $retention['usage_days']]);
    }

    public function testTheUsageTabShowsOnlyTheRetainedDays(): void
    {
        $tenant = $this->tenant('mailkern-acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'mailkern-owner@example.com'));
        $this->db->insert('usage_daily', ['tenant_id' => $tenant->id, 'day' => '2026-11-01', 'metric' => 'messages_accepted', 'count' => 9]);
        $this->db->insert('usage_daily', ['tenant_id' => $tenant->id, 'day' => '2026-11-10', 'metric' => 'messages_accepted', 'count' => 4]);

        $page = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/usage", query: ['from' => '2026-10-01', 'to' => '2026-12-03']));
        $days = array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//tr/@data-day') ?: []));
        self::assertSame('2026-12-03', $days[0]);
        self::assertSame('2026-11-03', $days[count($days) - 1], 'the first kept day is the last row: no zeros for the days that are gone');
        self::assertCount(31, $days);
        self::assertSame('2026-11-03', $page->query('//*[@data-retained-since]/@data-retained-since')->item(0)?->nodeValue);
        $partial = trim((string) preg_replace('/\s+/', ' ', (string) $page->query('//*[@data-partial]')->item(0)?->textContent));
        self::assertSame('Counts before 2026-11-03 are no longer kept, so these totals cover 2026-11-03 to 2026-12-03 only.', $partial);
        self::assertSame('4', trim((string) $page->query("//*[@data-total='messages_accepted']/p[2]")->item(0)?->textContent), 'the purged day is not in the totals');

        // The default range lies inside the window: no notice.
        self::assertSame(0, $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/usage"))->query('//*[@data-partial]')->length);
    }

    public function testTheOperatorsUsagePageSaysTheWindowEveryTenantKeeps(): void
    {
        $this->tenant('mailkern-acme');
        $page = $this->dom($this->browser($this->operatorSession(), 'GET', '/usage', query: ['from' => '2026-09-01', 'to' => '2026-10-01']));
        $text = trim((string) preg_replace('/\s+/', ' ', (string) $page->query('//*[@data-retained-since]')->item(0)?->textContent));
        self::assertStringContainsString('Daily counts are kept from 2026-11-03 for every tenant', $text);
        self::assertStringContainsString('nothing in this range is kept', (string) $page->query('//*[@data-partial]')->item(0)?->textContent);
    }
}
