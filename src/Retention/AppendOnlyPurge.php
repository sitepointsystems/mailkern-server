<?php

declare(strict_types=1);

namespace Mailkern\Retention;

use Mailkern\Db\Connection;
use Mailkern\Tenants\Tenant;

/**
 * The one path that deletes from the append-only tables `audit_events` and `usage_daily` (work item #345) and
 * `mail_trace_events` (#415).
 * Nothing else in the app deletes from them: no API operation, MCP tool, page or other class, which
 * `Architecture\CodeRulesTest::testOnlyTheRetentionPathDeletesAuditEventsUsageCountsAndMailTraces` checks in the code and
 * `Contract\RetentionAuditUsageApiTest` in the API. Erasing a tenant takes its rows through the foreign keys
 * (ON DELETE CASCADE), not through a statement here.
 *
 * Only RetentionPurge calls it, and every method refuses a cutoff inside Tenant::RETENTION_FLOOR_DAYS of now,
 * so a wrong setting can never purge inside the 30 days. One statement deletes at most $limit rows by key.
 */
final class AppendOnlyPurge
{
    /** The purge's own record, `tenant.retention_purged` and `platform.retention_purged`, outlives the window. */
    public const array PURGE_RECORDS = ['tenant.retention_purged', 'platform.retention_purged'];

    /**
     * The platform's record of each tenant's creation and permanent deletion (work item #709, decided under the owner's
     * delegation): tenant_id NULL, the tenant's id and name at the time, who and when. Never purged.
     */
    public const array LIFECYCLE_RECORDS = ['platform.tenant_created', 'tenant.erased'];

    public function __construct(private readonly Connection $db)
    {
    }

    /**
     * Audit events of the tenant (null: the platform's own, tenant_id NULL) created before $cutoff, except the
     * purge's own records; or, with $purgeRecords, only those (they have their own, longer window). The platform's
     * LIFECYCLE_RECORDS are never deleted here.
     */
    public function auditEventsBefore(?int $tenantId, \DateTimeImmutable $cutoff, \DateTimeImmutable $now, int $limit, bool $purgeRecords = false): int
    {
        self::guard($cutoff, $now);
        $in = "'" . implode("','", self::PURGE_RECORDS) . "'";
        $kept = $tenantId === null ? " AND action NOT IN ('" . implode("','", self::LIFECYCLE_RECORDS) . "')" : '';
        return $this->db->execute(
            'DELETE FROM audit_events WHERE ' . ($tenantId === null ? 'tenant_id IS NULL' : 'tenant_id = ?')
            . ' AND created_at < ? AND action ' . ($purgeRecords ? 'IN' : 'NOT IN') . " ($in)$kept ORDER BY id LIMIT " . max(1, $limit),
            [...($tenantId === null ? [] : [$tenantId]), $this->db->format($cutoff)],
        );
    }

    /** The tenant's daily usage counts of days before $firstKeptDay (Y-m-d). */
    public function usageDaysBefore(int $tenantId, string $firstKeptDay, \DateTimeImmutable $now, int $limit): int
    {
        self::guard(new \DateTimeImmutable($firstKeptDay . ' 00:00:00', new \DateTimeZone('UTC')), $now);
        return $this->db->execute('DELETE FROM usage_daily WHERE tenant_id = ? AND day < ? ORDER BY day, metric LIMIT ' . max(1, $limit), [$tenantId, $firstKeptDay]);
    }

    /** The tenant's mail trace events (#415) that happened before $cutoff. */
    public function traceEventsBefore(int $tenantId, \DateTimeImmutable $cutoff, \DateTimeImmutable $now, int $limit): int
    {
        self::guard($cutoff, $now);
        return $this->db->execute(
            'DELETE FROM mail_trace_events WHERE tenant_id = ? AND at < ? ORDER BY at, trace_id, seq LIMIT ' . max(1, $limit),
            [$tenantId, $cutoff->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d H:i:s.u')],
        );
    }

    private static function guard(\DateTimeImmutable $cutoff, \DateTimeImmutable $now): void
    {
        $floor = $now->modify('-' . Tenant::RETENTION_FLOOR_DAYS . ' days');
        if ($cutoff > $floor) {
            throw new \LogicException('Refused: audit events and usage counts are never purged inside ' . Tenant::RETENTION_FLOOR_DAYS . ' days.');
        }
    }
}
