<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Retention\AppendOnlyPurge;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Work item #345 (the owner's decision of 2026-12-04): audit events and daily usage counts are kept 30 days by
 * default, per tenant like the other retention periods, never less than 30; the hourly purge deletes older ones
 * in batches through the one path that may, keeps its own record for a year, and erasing a tenant still erases
 * everything. The clock stands at 2026-12-03 12:00 UTC.
 */
final class AuditUsageRetentionTest extends AppTestCase
{
    private int $events = 0;

    public function testBothKindsArePurgedOnlyPastThePeriodAndTheRunIsIdempotent(): void
    {
        $tenant = $this->tenant('mailkern-acme');
        $old = $this->event($tenant->id, 'api_key.created', '-30 days -1 minute');
        $edge = $this->event($tenant->id, 'api_key.created', '-30 days +1 minute');
        $recent = $this->event($tenant->id, 'member.created', '-2 days');
        $this->usage($tenant->id, ['2026-11-02', '2026-11-03', '2026-11-04', '2026-12-03']);

        $counts = $this->services->retentionPurge()->purgeTenant($this->fresh($tenant));
        self::assertSame([1, 1, 0], [$counts['audit_events'], $counts['usage_daily'], $counts['purge_records']]);
        self::assertSame([$edge, $recent], $this->eventIds($tenant->id, exceptPurges: true), 'inside the 30 days nothing goes');
        self::assertNotContains($old, $this->eventIds($tenant->id));
        self::assertSame(['2026-11-03', '2026-11-04', '2026-12-03'], $this->days($tenant->id), 'the day 30 days back is kept');

        // The purge's own record: counts and settings, never content.
        $record = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE tenant_id = ? AND action = 'tenant.retention_purged'", [$tenant->id]), true);
        self::assertSame([1, 1, 30, 30], [$record['audit_events'], $record['usage_daily'], $record['audit_days'], $record['usage_days']]);
        self::assertSame([], array_diff(array_keys($record), ['messages', 'delivery_attempts', 'delivery_events', 'webhook_deliveries', 'outbox_events', 'message_bodies', 'message_bodies_emptied', 'raw_events', 'usage_marks', 'notices', 'audit_events', 'usage_daily', 'trace_events', 'trace_days', 'purge_records', 'message_bodies_days', 'ledger_days', 'audit_days', 'usage_days', 'quarantine_expired', 'quarantine_evicted', 'quarantine_days']), 'counts and settings only');

        // Running again deletes nothing and records nothing.
        self::assertSame(0, array_sum($this->services->retentionPurge()->purgeTenant($this->fresh($tenant))));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'tenant.retention_purged'"));
    }

    public function testThePurgesOwnRecordsOutliveTheWindowForAYear(): void
    {
        $tenant = $this->tenant('mailkern-acme');
        $kept = $this->event($tenant->id, 'tenant.retention_purged', '-200 days');
        $gone = $this->event($tenant->id, 'tenant.retention_purged', '-366 days');
        $counts = $this->services->retentionPurge()->purgeTenant($this->fresh($tenant));
        self::assertSame(1, $counts['purge_records']);
        $ids = $this->eventIds($tenant->id);
        self::assertContains($kept, $ids, 'a purge record 200 days old stays: the trail of purges survives');
        self::assertNotContains($gone, $ids);
    }

    public function testATenantOnALongerSettingKeepsItsRowsAndAChildKeepsItsParents(): void
    {
        $op = $this->operatorActor();
        $parent = $this->tenant('mailkern-parent');
        $this->services->tenantService()->update($op, $parent->publicId, 1, ['retention' => ['audit_days' => 90, 'usage_days' => 60]]);
        $child = $this->services->tenantService()->createChild($op, $parent->publicId, ['name' => 'mailkern-child']);
        $own = $this->services->tenantService()->createChild($op, $parent->publicId, ['name' => 'mailkern-own', 'retention' => ['audit_days' => 30]]);
        $plain = $this->tenant('mailkern-plain');
        foreach ([$parent, $child, $own, $plain] as $t) {
            $this->event($t->id, 'api_key.created', '-45 days');
            $this->event($t->id, 'api_key.created', '-91 days');
            $this->usage($t->id, ['2026-10-01', '2026-10-15']);
        }
        self::assertSame(['message_bodies_days' => 3, 'ledger_days' => 30, 'audit_days' => 90, 'usage_days' => 60, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $this->fresh($child)->effectiveRetention(), 'the parent\'s setting');
        $this->services->retentionPurge()->run();

        self::assertSame(1, $this->rowsOf('audit_events', $parent->id, "action = 'api_key.created'"), 'the parent keeps 90 days');
        self::assertSame(1, $this->rowsOf('audit_events', $child->id, "action = 'api_key.created'"), 'so does its child without a setting');
        self::assertSame(0, $this->rowsOf('audit_events', $own->id, "action = 'api_key.created'"), 'a child with its own 30 days does not');
        self::assertSame(0, $this->rowsOf('audit_events', $plain->id, "action = 'api_key.created'"), 'the default is 30 days');
        self::assertSame(['2026-10-15'], $this->days($parent->id), '60 days of usage: 2026-10-04 onwards');
        self::assertSame(['2026-10-15'], $this->days($child->id));
        self::assertSame(['2026-10-15'], $this->days($own->id), 'its own audit setting; usage_days still its parent\'s');
        self::assertSame([], $this->days($plain->id));
    }

    public function testThePlatformsOwnEventsAreKeptForTheDefault(): void
    {
        $gone = $this->event(null, 'user.created', '-31 days');
        $kept = $this->event(null, 'user.created', '-29 days');
        $totals = $this->services->retentionPurge()->run();
        self::assertSame(1, $totals['platform_audit_events']);
        $ids = $this->eventIds(null);
        self::assertContains($kept, $ids);
        self::assertNotContains($gone, $ids);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE tenant_id IS NULL AND action = 'platform.retention_purged'"));
    }

    /** #709: the platform's record of each tenant's creation and erasure outlives every window. */
    public function testThePlatformKeepsEachTenantsCreationAndErasureForGood(): void
    {
        $created = $this->event(null, 'platform.tenant_created', '-3000 days');
        $erased = $this->event(null, 'tenant.erased', '-3000 days');
        $other = $this->event(null, 'user.created', '-3000 days');
        $this->services->retentionPurge()->run();
        $ids = $this->eventIds(null);
        self::assertContains($created, $ids);
        self::assertContains($erased, $ids);
        self::assertNotContains($other, $ids);
        // a tenant's own tenant.created goes with its window like the rest of its trail
        $tenant = $this->tenant('mailkern-old');
        $this->db->execute("UPDATE audit_events SET created_at = ? WHERE tenant_id = ? AND action = 'tenant.created'", [$this->db->format($this->clock->now()->modify('-31 days')), $tenant->id]);
        $this->services->retentionPurge()->purgeTenant($this->fresh($tenant));
        self::assertSame(0, $this->rowsOf('audit_events', $tenant->id, "action = 'tenant.created'"));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE tenant_id IS NULL AND action = 'platform.tenant_created' AND target_public_id = ?", [$tenant->publicId]));
    }

    public function testTheDedicatedPathRefusesToPurgeInsideThirtyDays(): void
    {
        $tenant = $this->tenant('mailkern-acme');
        $this->event($tenant->id, 'api_key.created', '-10 days');
        $this->usage($tenant->id, ['2026-11-20']);
        $purge = new AppendOnlyPurge($this->db);
        $now = $this->clock->now();
        foreach ([
            fn () => $purge->auditEventsBefore($tenant->id, $now->modify('-29 days'), $now, 500),
            fn () => $purge->usageDaysBefore($tenant->id, '2026-11-04', $now, 500),
        ] as $call) {
            try {
                $call();
                self::fail('purged inside 30 days');
            } catch (\LogicException $e) {
                self::assertStringContainsString('never purged inside 30 days', $e->getMessage());
            }
        }
        self::assertSame(1, $this->rowsOf('audit_events', $tenant->id, "action = 'api_key.created'"));
        self::assertSame(['2026-11-20'], $this->days($tenant->id));

        // A setting below 30 cannot be saved, and a stored one is read as 30.
        $this->db->execute('UPDATE tenants SET retention = ? WHERE id = ?', ['{"audit_days": 5, "usage_days": 1}', $tenant->id]);
        self::assertSame([30, 30], array_values(array_intersect_key($this->fresh($tenant)->effectiveRetention(), ['audit_days' => 1, 'usage_days' => 1])));
        $this->services->retentionPurge()->purgeTenant($this->fresh($tenant));
        self::assertSame(1, $this->rowsOf('audit_events', $tenant->id, "action = 'api_key.created'"));
    }

    public function testErasingATenantStillErasesEverything(): void
    {
        $op = $this->operatorActor();
        $tenant = $this->tenant('mailkern-erase');
        $this->event($tenant->id, 'api_key.created', '-1 day');
        $this->usage($tenant->id, ['2026-12-02', '2026-12-03']);
        $this->services->tenantService()->delete($op, $tenant->publicId);
        $preview = $this->services->tenantService()->previewHardDelete($op, $tenant->publicId);
        $this->services->tenantService()->hardDelete($op, $tenant->publicId, $preview['confirm_token']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM audit_events WHERE tenant_id = ?', [$tenant->id]));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM usage_daily WHERE tenant_id = ?', [$tenant->id]));
        // ...but its creation and its erasure stay in the platform's log (#709): id, name at the time, who and when
        $platform = $this->db->rows('SELECT action, actor_label, detail FROM audit_events WHERE tenant_id IS NULL AND target_public_id = ? ORDER BY id', [$tenant->publicId]);
        self::assertSame(['platform.tenant_created', 'tenant.erased'], array_column($platform, 'action'));
        self::assertSame(['system', $op->label], array_column($platform, 'actor_label'));
        $made = json_decode((string) $platform[0]['detail'], true);
        self::assertSame(['name' => 'mailkern-erase', 'parent_tenant_id' => null], $made);
        $gone = json_decode((string) $platform[1]['detail'], true);
        self::assertSame(['mailkern-erase', '2026-12-03T12:00:00.000Z'], [$gone['name'], $gone['created_at']]);
    }

    private function fresh(Tenant $tenant): Tenant
    {
        return $this->services->tenantRepository()->byId($tenant->id) ?? throw new \LogicException('no tenant');
    }

    /** An audit event created $ago before now; its public id. */
    private function event(?int $tenantId, string $action, string $ago): string
    {
        $id = sprintf('aud_MAILKERN%016d', ++$this->events);
        $this->db->insert('audit_events', [
            'public_id' => $id, 'tenant_id' => $tenantId, 'actor_type' => 'system', 'actor_id' => null, 'actor_label' => 'Mailkern',
            'action' => $action, 'target_type' => 'tenant', 'target_public_id' => 'tnt_x', 'ip' => null, 'detail' => '{}',
            'created_at' => $this->db->format($this->clock->now()->modify($ago)),
        ]);
        return $id;
    }

    /** @param list<string> $days */
    private function usage(int $tenantId, array $days): void
    {
        foreach ($days as $day) {
            $this->db->insert('usage_daily', ['tenant_id' => $tenantId, 'day' => $day, 'metric' => 'messages_accepted', 'count' => 3]);
        }
    }

    /** @return list<string> */
    private function eventIds(?int $tenantId, bool $exceptPurges = false): array
    {
        $where = ($tenantId === null ? 'tenant_id IS NULL' : 'tenant_id = ' . $tenantId) . ($exceptPurges ? " AND action NOT LIKE '%.retention_purged'" : '');
        return array_map('strval', $this->db->column("SELECT public_id FROM audit_events WHERE $where AND public_id LIKE 'aud_MAILKERN%' ORDER BY created_at"));
    }

    /** @return list<string> */
    private function days(int $tenantId): array
    {
        return array_map(static fn ($d): string => substr((string) $d, 0, 10), $this->db->column('SELECT day FROM usage_daily WHERE tenant_id = ? ORDER BY day', [$tenantId]));
    }

    private function rowsOf(string $table, int $tenantId, string $where): int
    {
        return (int) $this->db->value("SELECT COUNT(*) FROM $table WHERE tenant_id = ? AND $where", [$tenantId]);
    }
}
