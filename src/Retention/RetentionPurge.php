<?php

declare(strict_types=1);

namespace Mailkern\Retention;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\MailServer\QuarantineService;
use Mailkern\Messages\Message;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * Retention (slice 13; docs/PLAN.md, section 9, and decision 10): what a tenant's settings say is old enough
 * goes, tenant by tenant, in small batches.
 *
 * - **Message bodies** older than message_bodies_days lose their MIME (emptied, `purged_at` set); the row, the
 *   messages and their ledger stay. Never a body any message still needs: queued (held or scheduled
 *   included), preparing or sending.
 * - **The ledger** older than ledger_days goes: the message with its attempts, events, outbox events and
 *   webhook deliveries (cascade), then bodies no message uses any more; webhook deliveries, outbox events and
 *   raw provider events of their own (work item #303: deliveries keep the body sent and every attempt, so they
 *   go with the ledger); and the per-message usage marks. Never a message in flight or one whose outbox event
 *   or webhook delivery is still pending.
 * - **Audit events and daily usage counts** (work item #345, the owner's decision of 2026-12-04) older than
 *   audit_days and usage_days (30 by default, never less) go through AppendOnlyPurge, the one path that may
 *   delete from those append-only tables. The purge's own records stay for PURGE_RECORD_DAYS (or the audit
 *   period, if longer), so the trail of purges outlives what they purged. The platform's own audit events
 *   (tenant_id NULL) are kept for the default audit period (purgePlatform).
 * - **The mail trace** (#415) older than trace_days (30 by default, never less) goes through AppendOnlyPurge too;
 *   the platform's trace events that reached no tenant go after the default trace_days (purgePlatform).
 * - **Held messages** (M6.3) older than quarantine_days (30 by default) are deleted by the mail server and their
 *   rows say expired (QuarantineService::expire), at most EXPIRE_BATCH a tenant a run.
 * - Each statement touches at most BATCH rows by primary key and commits on its own, so no table is locked
 *   for long; a run stops after MAX_BATCHES per kind and tenant, and the next run goes on. Running it twice
 *   does nothing the second time.
 * - Each tenant purge that removed anything writes one append-only audit event, `tenant.retention_purged`,
 *   with the counts and the settings, never content.
 */
final class RetentionPurge
{
    public const int BATCH = 500;
    public const int MAX_BATCHES = 20;

    /** How long the purge's own audit records are kept (#345): a year, or the tenant's audit period if longer. */
    public const int PURGE_RECORD_DAYS = 365;

    public function __construct(
        private readonly Connection $db,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
        private readonly Clock $clock,
        private readonly AppendOnlyPurge $appendOnly,
        private readonly ?QuarantineService $quarantine = null,
    ) {
    }

    /** @return array<string, int> totals over every tenant, and the platform's own audit events */
    public function run(): array
    {
        $totals = [];
        foreach ($this->tenants->allIds() as $id) {
            $tenant = $this->tenants->byId($id);
            if ($tenant === null) {
                continue;
            }
            foreach ($this->purgeTenant($tenant) as $kind => $count) {
                $totals[$kind] = ($totals[$kind] ?? 0) + $count;
            }
        }
        foreach ($this->purgePlatform() as $kind => $count) {
            $totals["platform_$kind"] = $count;
        }
        return $totals;
    }

    /**
     * The platform's own audit events (tenant_id NULL: users, operators, view-as) are kept for Mailkern's default
     * audit period (#345); the platform has no setting of its own. Its record of each tenant's creation and erasure
     * (AppendOnlyPurge::LIFECYCLE_RECORDS, #709) is kept for good. Recorded as
     * `platform.retention_purged` with the count. So are the mail server's trace events that never reached a
     * tenant, the connections themselves included (mail_connection_events, #415): Mailkern's default trace period.
     *
     * @return array{audit_events: int, purge_records: int, connection_events: int}
     */
    public function purgePlatform(): array
    {
        $now = $this->clock->now();
        $days = Tenant::RETENTION_DEFAULTS['audit_days'];
        $traceDays = Tenant::RETENTION_DEFAULTS['trace_days'];
        $counts = [
            'audit_events' => $this->appendOnlyBatches(fn (): int => $this->appendOnly->auditEventsBefore(null, $now->modify("-$days days"), $now, self::BATCH)),
            'purge_records' => $this->appendOnlyBatches(fn (): int => $this->appendOnly->auditEventsBefore(null, $now->modify('-' . self::PURGE_RECORD_DAYS . ' days'), $now, self::BATCH, purgeRecords: true)),
            'connection_events' => $this->deleteInBatches(
                'DELETE FROM mail_connection_events WHERE at < ? ORDER BY at LIMIT ' . self::BATCH,
                [$now->modify("-$traceDays days")->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d H:i:s.u')],
            ),
        ];
        if (array_sum($counts) > 0) {
            $this->audit->record(Actor::system(), null, 'platform.retention_purged', 'platform', 'platform', $counts + ['audit_days' => $days, 'trace_days' => $traceDays, 'purge_record_days' => self::PURGE_RECORD_DAYS]);
        }
        return $counts;
    }

    /** @return array<string, int> what went, by kind */
    public function purgeTenant(Tenant $tenant): array
    {
        $retention = $tenant->effectiveRetention();
        $now = $this->clock->now();
        $ledgerCutoff = $this->db->format($now->modify('-' . $retention['ledger_days'] . ' days'));
        $bodyCutoff = $this->db->format($now->modify('-' . $retention['message_bodies_days'] . ' days'));
        $t = $tenant->id;

        $counts = ['messages' => 0, 'delivery_attempts' => 0, 'delivery_events' => 0, 'webhook_deliveries' => 0, 'outbox_events' => 0, 'message_bodies' => 0, 'message_bodies_emptied' => 0, 'raw_events' => 0, 'usage_marks' => 0, 'notices' => 0, 'audit_events' => 0, 'usage_daily' => 0, 'trace_events' => 0, 'purge_records' => 0];

        // 1. The ledger: messages past it, with what cascades from them.
        $this->batches(function () use ($t, $ledgerCutoff, &$counts): int {
            $ids = array_map('intval', $this->db->column(
                'SELECT m.id FROM messages m WHERE m.tenant_id = ? AND m.created_at < ? AND m.updated_at < ? AND m.state NOT IN (' . self::inFlight() . ')'
                . " AND NOT EXISTS (SELECT 1 FROM outbox_events o WHERE o.message_id = m.id AND o.state = 'pending')"
                . " AND NOT EXISTS (SELECT 1 FROM webhook_deliveries d WHERE d.message_id = m.id AND d.state = 'pending')"
                . ' ORDER BY m.id LIMIT ' . self::BATCH,
                [$t, $ledgerCutoff, $ledgerCutoff],
            ));
            if ($ids === []) {
                return 0;
            }
            $in = implode(',', $ids);
            $counts['delivery_attempts'] += (int) $this->db->value("SELECT COUNT(*) FROM delivery_attempts WHERE tenant_id = ? AND message_id IN ($in)", [$t]);
            $counts['delivery_events'] += (int) $this->db->value("SELECT COUNT(*) FROM delivery_events WHERE tenant_id = ? AND message_id IN ($in)", [$t]);
            $counts['webhook_deliveries'] += (int) $this->db->value("SELECT COUNT(*) FROM webhook_deliveries WHERE tenant_id = ? AND message_id IN ($in)", [$t]);
            $counts['outbox_events'] += (int) $this->db->value("SELECT COUNT(*) FROM outbox_events WHERE tenant_id = ? AND message_id IN ($in)", [$t]);
            $deleted = $this->db->execute("DELETE FROM messages WHERE tenant_id = ? AND id IN ($in) AND state NOT IN (" . self::inFlight() . ')', [$t]);
            $counts['messages'] += $deleted;
            return count($ids);
        });

        // 2. Bodies no message uses any more, once past the ledger (their idempotency key goes with them).
        $counts['message_bodies'] = $this->deleteInBatches(
            'DELETE FROM message_bodies WHERE tenant_id = ? AND created_at < ? AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.body_id = message_bodies.id) LIMIT ' . self::BATCH,
            [$t, $ledgerCutoff],
        );

        // 3. Webhook deliveries (#303), outbox events and raw provider events of their own, past the ledger.
        $counts['webhook_deliveries'] += $this->deleteInBatches("DELETE FROM webhook_deliveries WHERE tenant_id = ? AND created_at < ? AND state <> 'pending' LIMIT " . self::BATCH, [$t, $ledgerCutoff]);
        $counts['outbox_events'] += $this->deleteInBatches("DELETE FROM outbox_events WHERE tenant_id = ? AND created_at < ? AND state <> 'pending' LIMIT " . self::BATCH, [$t, $ledgerCutoff]);
        $counts['raw_events'] = $this->deleteInBatches("DELETE FROM provider_raw_events WHERE tenant_id = ? AND received_at < ? AND state <> 'received' LIMIT " . self::BATCH, [$t, $ledgerCutoff]);
        $counts['usage_marks'] = $this->deleteInBatches('DELETE FROM usage_subjects WHERE tenant_id = ? AND created_at < ? LIMIT ' . self::BATCH, [$t, $ledgerCutoff]);
        // Closed notices (#304) go with the ledger; an open one stays until it is dismissed or resolved.
        $counts['notices'] = $this->deleteInBatches("DELETE FROM notices WHERE tenant_id = ? AND state <> 'open' AND created_at < ? LIMIT " . self::BATCH, [$t, $ledgerCutoff]);

        // 4. Bodies past their own retention: the MIME goes, the ledger stays. One statement decides, so a body
        //    a message still needs is never emptied.
        $counts['message_bodies_emptied'] = $this->deleteInBatches(
            "UPDATE message_bodies SET mime_encrypted = '', purged_at = ? WHERE tenant_id = ? AND purged_at IS NULL AND created_at < ?"
            . ' AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.body_id = message_bodies.id AND m.state IN (' . self::inFlight() . '))'
            . ' LIMIT ' . self::BATCH,
            [$this->db->format($now), $t, $bodyCutoff],
        );

        // 5. Audit events and daily usage counts (#345) past their own periods, through the one path that may
        //    delete them. The purge's own records stay longer (PURGE_RECORD_DAYS), so the trail of purges survives.
        $auditCutoff = $now->modify('-' . $retention['audit_days'] . ' days');
        $firstUsageDay = $now->setTimezone(new \DateTimeZone('UTC'))->modify('-' . $retention['usage_days'] . ' days')->format('Y-m-d');
        $counts['audit_events'] = $this->appendOnlyBatches(fn (): int => $this->appendOnly->auditEventsBefore($t, $auditCutoff, $now, self::BATCH));
        $counts['usage_daily'] = $this->appendOnlyBatches(fn (): int => $this->appendOnly->usageDaysBefore($t, $firstUsageDay, $now, self::BATCH));
        $traceCutoff = $now->modify('-' . $retention['trace_days'] . ' days');
        $counts['trace_events'] = $this->appendOnlyBatches(fn (): int => $this->appendOnly->traceEventsBefore($t, $traceCutoff, $now, self::BATCH));
        $counts['purge_records'] = $this->appendOnlyBatches(fn (): int => $this->appendOnly->auditEventsBefore($t, $now->modify('-' . max(self::PURGE_RECORD_DAYS, $retention['audit_days']) . ' days'), $now, self::BATCH, purgeRecords: true));

        // 6. Held messages past quarantine_days (M6.3): the mail server deletes each, the row says expired.
        $counts['quarantine_expired'] = $this->quarantine?->expire($tenant, $retention['quarantine_days'], $now) ?? 0;
        // 7. Held messages above the tenant's quarantine cap (#1549): the oldest are evicted the same way.
        $counts['quarantine_evicted'] = $this->quarantine?->trim($tenant) ?? 0;

        if (array_sum($counts) > 0) {
            $this->audit->record(Actor::system(), $tenant->id, 'tenant.retention_purged', 'tenant', $tenant->publicId, $counts + [
                'message_bodies_days' => $retention['message_bodies_days'],
                'ledger_days' => $retention['ledger_days'],
                'audit_days' => $retention['audit_days'],
                'usage_days' => $retention['usage_days'],
                'trace_days' => $retention['trace_days'],
                'quarantine_days' => $retention['quarantine_days'],
            ]);
        }
        return $counts;
    }

    /** Runs $batch until it touches fewer rows than a batch, or MAX_BATCHES times; the rows it touched. */
    private function appendOnlyBatches(callable $batch): int
    {
        $total = 0;
        $this->batches(function () use ($batch, &$total): int {
            $affected = $batch();
            $total += $affected;
            return $affected;
        });
        return $total;
    }

    /** The states in which a message still needs its body and its ledger, for SQL (held and scheduled mail is queued). */
    private static function inFlight(): string
    {
        return "'" . implode("','", Message::IN_FLIGHT) . "'";
    }

    /** @param list<mixed> $params */
    private function deleteInBatches(string $sql, array $params): int
    {
        $total = 0;
        $this->batches(function () use ($sql, $params, &$total): int {
            $affected = $this->db->execute($sql, $params);
            $total += $affected;
            return $affected;
        });
        return $total;
    }

    /** Runs $batch until it touches fewer rows than a batch, or MAX_BATCHES times. */
    private function batches(callable $batch): void
    {
        for ($i = 0; $i < self::MAX_BATCHES; $i++) {
            if ($batch() < self::BATCH) {
                return;
            }
        }
    }
}
