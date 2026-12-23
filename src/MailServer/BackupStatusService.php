<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;

/**
 * How the mail server's backups go (work item #1724; platform_backups.get), for platform operators only: what mk-mail's
 * /healthz says under backups (#1719), with the verdict on its age, which mk-mail leaves to its reader.
 *
 * - The backup is late when the last run that covered every tenant ended over 7 hours ago (runs are 6 hours apart), and
 *   critical over 13 hours (two missed runs). A last run that failed, or none at all, is critical.
 * - The restore check is a warning when the last one failed, or the last passed one is over 35 days old or missing.
 * - Nothing recorded or readable is no warning while no mail server is set, or no tenant has mail on it: there is
 *   nothing to back up.
 * - Every field is checked before it is passed on; a report that does not hold what it should is unknown.
 */
final class BackupStatusService
{
    public const int LATE_AFTER_SECONDS = 7 * 3600;
    public const int CRITICAL_AFTER_SECONDS = 13 * 3600;
    public const int CHECK_LATE_AFTER_SECONDS = 35 * 86400;
    /** What mk-mail names at most (backupstatus.MaxReportedIDs). */
    private const int MAX_FAILED = 20;
    private const string STORE_ID = '/^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/D';

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly ?MailServerHealth $health,
    ) {
    }

    /** @return array<string, mixed> */
    public function get(Actor $actor): array
    {
        Access::requireOperator($actor);
        [$report, $reason] = $this->read();
        $hasMail = $reason !== 'not_configured' && $this->db->value('SELECT 1 FROM tenants WHERE mail_store_id IS NOT NULL LIMIT 1') !== null;
        return [
            'object' => 'platform_backups',
            'unknown_reason' => $reason,
            'backup' => $this->backup($report, $hasMail),
            'restore_check' => $this->check($report, $hasMail),
            'late_after_seconds' => self::LATE_AFTER_SECONDS,
            'critical_after_seconds' => self::CRITICAL_AFTER_SECONDS,
            'check_late_after_seconds' => self::CHECK_LATE_AFTER_SECONDS,
        ];
    }

    /**
     * mk-mail's report with its runs checked, or null and why there is none.
     *
     * @return array{0: ?array<string, ?array<string, mixed>>, 1: ?string}
     */
    private function read(): array
    {
        if ($this->health === null) {
            return [null, 'not_configured'];
        }
        try {
            $health = $this->health->health();
        } catch (MailServerUnavailable) {
            return [null, 'not_answering'];
        }
        $b = $health['backups'] ?? null;
        if ($b === null) {
            return [null, 'not_reported'];
        }
        $state = is_array($b) ? ($b['state'] ?? null) : null;
        if (!is_array($b) || !in_array($state, ['recorded', 'none'], true)) {
            return [null, 'unreadable'];
        }
        $report = ['last_backup' => null, 'last_good_backup' => null, 'last_check' => null, 'last_good_check' => null];
        if ($state === 'none') {
            return [$report, null];
        }
        foreach (array_keys($report) as $key) {
            if (($b[$key] ?? null) === null) {
                continue;
            }
            $run = self::run($b[$key], str_ends_with($key, 'backup') ? ['tenant_count', 'failed', 'bytes'] : ['missing', 'damaged']);
            if ($run === null || (str_starts_with($key, 'last_good') && !$run['ok'])) {
                return [null, 'unreadable'];
            }
            $report[$key] = $run;
        }
        return [$report, null];
    }

    /**
     * One run as mk-mail wrote it, or null when a field is not what it should be.
     *
     * @param list<string> $counts
     * @return array<string, mixed>|null
     */
    private static function run(mixed $v, array $counts): ?array
    {
        if (!is_array($v) || !is_bool($v['ok'] ?? null)) {
            return null;
        }
        $run = ['ok' => $v['ok']];
        foreach (['started_at', 'finished_at'] as $key) {
            $t = is_string($v[$key] ?? null) && strlen($v[$key]) <= 40 ? MailTrace::time($v[$key]) : null;
            if ($t === null) {
                return null;
            }
            $run[$key] = $t->format('Y-m-d\TH:i:s\Z');
        }
        foreach ($counts as $key) {
            if (!is_int($v[$key] ?? null) || $v[$key] < 0) {
                return null;
            }
            $run[$key] = $v[$key];
        }
        $ids = is_array($v['failed_ids'] ?? null) ? $v['failed_ids'] : [];
        $run['failed_ids'] = array_slice(array_values(array_filter($ids, static fn (mixed $id): bool => is_string($id) && preg_match(self::STORE_ID, $id) === 1)), 0, self::MAX_FAILED);
        return $run;
    }

    /**
     * @param array<string, ?array<string, mixed>>|null $report
     * @return array<string, mixed>
     */
    private function backup(?array $report, bool $hasMail): array
    {
        $last = $report['last_backup'] ?? null;
        $good = $report['last_good_backup'] ?? null;
        $age = $this->age($good);
        [$state, $level] = match (true) {
            $report === null => ['unknown', $hasMail ? 'warning' : 'ok'],
            $last === null => ['never_run', $hasMail ? 'critical' : 'ok'],
            !$last['ok'] => ['failed', 'critical'],
            $age === null || $age > self::CRITICAL_AFTER_SECONDS => ['late', 'critical'],
            $age > self::LATE_AFTER_SECONDS => ['late', 'warning'],
            default => ['ok', 'ok'],
        };
        return [
            'state' => $state,
            'level' => $level,
            'last' => $last === null ? null : [
                'started_at' => $last['started_at'],
                'finished_at' => $last['finished_at'],
                'ok' => $last['ok'],
                'tenants' => $last['tenant_count'],
                'tenants_backed_up' => max(0, $last['tenant_count'] - $last['failed']),
                'tenants_failed' => $last['failed'],
                'bytes' => $last['bytes'],
                'failed_tenants' => $this->failedTenants($last['failed_ids']),
            ],
            'last_good_at' => $good['finished_at'] ?? null,
            'last_good_age_seconds' => $age,
        ];
    }

    /**
     * @param array<string, ?array<string, mixed>>|null $report
     * @return array<string, mixed>
     */
    private function check(?array $report, bool $hasMail): array
    {
        $last = $report['last_check'] ?? null;
        $good = $report['last_good_check'] ?? null;
        $age = $this->age($good);
        $state = match (true) {
            $report === null => 'unknown',
            $last === null => 'never_run',
            !$last['ok'] => 'failed',
            $age === null || $age > self::CHECK_LATE_AFTER_SECONDS => 'late',
            default => 'ok',
        };
        $quiet = $state === 'ok' || (!$hasMail && in_array($state, ['unknown', 'never_run'], true));
        return [
            'state' => $state,
            'level' => $quiet ? 'ok' : 'warning',
            'last' => $last === null ? null : array_diff_key($last, ['failed_ids' => true]),
            'last_good_at' => $good['finished_at'] ?? null,
            'last_good_age_seconds' => $age,
        ];
    }

    /** @param array<string, mixed>|null $run */
    private function age(?array $run): ?int
    {
        return $run === null ? null : max(0, $this->clock->now()->getTimestamp() - (new \DateTimeImmutable((string) $run['finished_at']))->getTimestamp());
    }

    /**
     * The failed tenants by name; one the control plane does not know (erased since) keeps its store id only.
     *
     * @param list<string> $ids
     * @return list<array{store_id: string, tenant_id: ?string, name: ?string}>
     */
    private function failedTenants(array $ids): array
    {
        if ($ids === []) {
            return [];
        }
        $rows = $this->db->rows('SELECT mail_store_id, public_id, name FROM tenants WHERE mail_store_id IN (' . implode(',', array_fill(0, count($ids), '?')) . ')', $ids);
        $known = array_column($rows, null, 'mail_store_id');
        return array_map(static fn (string $id): array => [
            'store_id' => $id,
            'tenant_id' => isset($known[$id]) ? (string) $known[$id]['public_id'] : null,
            'name' => isset($known[$id]) ? (string) $known[$id]['name'] : null,
        ], $ids);
    }
}
