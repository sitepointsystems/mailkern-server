<?php

declare(strict_types=1);

namespace Mailkern\Usage;

use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\MailServer\TenantStorage;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenancy\SendingPolicy;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * Reading usage (R9, slice 10): the counters of usage_daily by UTC day and metric, derived from the ledger
 * by UsageRecorder and never edited. Who reads what, as for the audit log: an operator every tenant's (or one
 * tenant's), an API key its own tenant's, a member one tenant at a time where their role includes usage:read.
 * Another tenant's usage does not exist for them (404).
 *
 * A report covers a range of days (at most 366, the last 30 by default) and holds the totals of the range,
 * the rows of usage_daily, newest day first and paged, and for one tenant its limits and today's use of them.
 * Days and metrics without use have no row: they read zero.
 *
 * Counts are kept for the tenant's usage_days (#345, 30 by default): `retained_since` is the first day the report
 * can hold, and `partial` says the range asked for starts before it. Days before it are neither returned nor
 * counted in the totals, and no row is made up for them.
 */
final class UsageService
{
    public const int MAX_DAYS = 366;
    public const int DEFAULT_DAYS = 30;
    public const int MAX_LIMIT = 1000;

    public function __construct(
        private readonly Connection $db,
        private readonly TenantRepository $tenants,
        private readonly Clock $clock,
        private readonly ?TenantStorage $storage = null,
    ) {
    }

    /**
     * @param array<string, mixed> $query tenant, from, to, metric, limit, cursor
     * @return array<string, mixed>
     */
    public function report(Actor $actor, array $query): array
    {
        $tenant = $this->tenantFor($actor, self::string($query, 'tenant'));
        $today = $this->clock->now()->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d');
        $to = self::day($query, 'to') ?? $today;
        $from = self::day($query, 'from') ?? (new \DateTimeImmutable($to))->modify('-' . (self::DEFAULT_DAYS - 1) . ' days')->format('Y-m-d');
        if ($from > $to) {
            throw Failure::field('/from', 'range', 'The first day (From) must be on or before the last day (To).');
        }
        if ((new \DateTimeImmutable($from))->diff(new \DateTimeImmutable($to))->days >= self::MAX_DAYS) {
            throw Failure::field('/from', 'range', 'A report covers at most ' . self::MAX_DAYS . ' days.');
        }
        $metric = self::string($query, 'metric');
        if ($metric !== null && !in_array($metric, UsageRecorder::METRICS, true)) {
            throw Failure::field('/metric', 'enum', 'Metric must be one of: ' . implode(', ', UsageRecorder::METRICS) . '.');
        }
        $rawLimit = self::string($query, 'limit') ?? '200';
        $limit = ctype_digit($rawLimit) ? (int) $rawLimit : 0;
        if ($limit < 1 || $limit > self::MAX_LIMIT) {
            throw Failure::field('/limit', 'range', 'Limit must be a whole number from 1 to ' . self::MAX_LIMIT . '.');
        }

        // Work item #345: daily counts are kept usage_days (30 by default, never less), then purged. The report
        // reads only the retained window and says where it starts; it never makes up the days before it. For
        // every tenant at once, the window every tenant keeps: the default, which no setting may go below.
        $keptDays = $tenant?->effectiveRetention()['usage_days'] ?? Tenant::RETENTION_DEFAULTS['usage_days'];
        $retainedSince = (new \DateTimeImmutable($today))->modify("-$keptDays days")->format('Y-m-d');

        $where = ['u.day BETWEEN ? AND ?'];
        $params = [max($from, $retainedSince), $to];
        if ($tenant !== null) {
            $where[] = 'u.tenant_id = ?';
            $params[] = $tenant->id;
        }
        if ($metric !== null) {
            $where[] = 'u.metric = ?';
            $params[] = $metric;
        }
        $totals = array_fill_keys($metric === null ? UsageRecorder::METRICS : [$metric], 0);
        foreach ($this->db->rows('SELECT u.metric, SUM(u.count) AS total FROM usage_daily u WHERE ' . implode(' AND ', $where) . ' GROUP BY u.metric', $params) as $row) {
            if (array_key_exists((string) $row['metric'], $totals)) {
                $totals[(string) $row['metric']] = (int) $row['total'];
            }
        }

        // Newest day first, then tenant, then the metrics' own order; the cursor is the last row's key.
        $order = 'FIELD(u.metric, ' . implode(', ', array_fill(0, count(UsageRecorder::METRICS), '?')) . ')';
        $pageWhere = $where;
        $pageParams = $params;
        $cursor = self::string($query, 'cursor');
        if ($cursor !== null) {
            [$cDay, $cTenant, $cMetric] = self::decodeCursor($cursor);
            $pageWhere[] = "(u.day < ? OR (u.day = ? AND (t.public_id > ? OR (t.public_id = ? AND $order > ?))))";
            array_push($pageParams, $cDay, $cDay, $cTenant, $cTenant, ...UsageRecorder::METRICS);
            $pageParams[] = $cMetric;
        }
        $rows = $this->db->rows(
            "SELECT u.tenant_id, t.public_id AS tenant_public_id, u.day, u.metric, u.count, $order AS metric_order FROM usage_daily u JOIN tenants t ON t.id = u.tenant_id WHERE " . implode(' AND ', $pageWhere)
            . " ORDER BY u.day DESC, t.public_id ASC, metric_order ASC LIMIT " . ($limit + 1),
            [...UsageRecorder::METRICS, ...$pageParams],
        );
        $next = null;
        if (count($rows) > $limit) {
            array_pop($rows);
            $last = $rows[count($rows) - 1];
            $next = self::encodeCursor((string) $last['day'], (string) $last['tenant_public_id'], (int) $last['metric_order']);
        }

        return [
            'object' => 'usage',
            'tenant_id' => $tenant?->publicId,
            'from' => $from,
            'to' => $to,
            'retained_since' => $retainedSince,
            'partial' => $from < $retainedSince,
            'metrics' => UsageRecorder::METRICS,
            'totals' => $totals,
            'today' => $tenant === null ? null : $this->today($tenant, $today),
            // #1550 S4: one tenant's mail storage against its cap, from mk-mail; null for every tenant at once, or
            // when the mail server is not set or does not answer
            'storage' => $tenant === null ? null : $this->storage?->report($tenant),
            'data' => array_map(static fn (array $r): array => [
                'tenant_id' => (string) $r['tenant_public_id'],
                'day' => substr((string) $r['day'], 0, 10),
                'metric' => (string) $r['metric'],
                'count' => (int) $r['count'],
            ], $rows),
            'next_cursor' => $next,
        ];
    }

    /**
     * A tenant's use of its daily limit today (UTC): accepted by SES, in flight (handed to SES, the answer not
     * known yet), the limit and what is left; held: messages waiting because the limit is reached.
     *
     * @return array{day: string, messages_accepted: int, messages_in_flight: int, messages_counted: int, daily_messages_limit: ?int, remaining: ?int, held_by_limit: int}
     */
    public function today(Tenant $tenant, ?string $day = null): array
    {
        $day ??= $this->clock->now()->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d');
        $accepted = (int) $this->db->value('SELECT count FROM usage_daily WHERE tenant_id = ? AND day = ? AND metric = ?', [$tenant->id, $day, UsageRecorder::ACCEPTED]);
        $inFlight = (int) $this->db->value("SELECT COUNT(*) FROM messages WHERE tenant_id = ? AND state = 'sending'", [$tenant->id]);
        $limit = $tenant->dailyMessageLimit();
        $held = (int) $this->db->value("SELECT COUNT(*) FROM messages WHERE tenant_id = ? AND state = 'queued' AND deleted_at IS NULL AND last_error LIKE ?", [$tenant->id, SendingPolicy::DAILY_LIMIT_HELD . '%']);
        // What the limit counts: a top-level tenant's limit covers its children too (slice 12); a child's, the child.
        $counted = $accepted + $inFlight;
        if (!$tenant->isChild()) {
            foreach ($this->tenants->liveChildIds($tenant->id) as $childId) {
                $counted += (int) $this->db->value('SELECT count FROM usage_daily WHERE tenant_id = ? AND day = ? AND metric = ?', [$childId, $day, UsageRecorder::ACCEPTED])
                    + (int) $this->db->value("SELECT COUNT(*) FROM messages WHERE tenant_id = ? AND state = 'sending'", [$childId]);
            }
        }
        return [
            'day' => $day,
            'messages_accepted' => $accepted,
            'messages_in_flight' => $inFlight,
            'messages_counted' => $counted,
            'daily_messages_limit' => $limit,
            'remaining' => $limit === null ? null : max(0, $limit - $counted),
            'held_by_limit' => $held,
        ];
    }

    /** The one tenant a report is about, or null for every tenant (operators only). */
    private function tenantFor(Actor $actor, ?string $publicId): ?Tenant
    {
        if ($actor->operator) {
            return $publicId === null ? null : ($this->tenants->find($publicId) ?? throw Failure::notFound('tenant'));
        }
        if ($actor->isApiKey()) {
            $own = $this->tenants->byId((int) $actor->tenantId) ?? throw Failure::notFound('tenant');
            $tenant = $own;
            if ($publicId !== null && $publicId !== $own->publicId) {
                // A parent's key reads a child's usage (slice 12); every other tenant does not exist for it.
                $tenant = $this->tenants->find($publicId);
                if ($tenant === null || !$actor->reachesAsParent($tenant->id)) {
                    throw Failure::notFound('tenant');
                }
            }
            Access::requireScope($actor, Scope::USAGE_READ, $tenant->id);
            return $tenant;
        }
        // A member reads one tenant's usage at a time, where their role includes usage:read.
        if ($publicId === null) {
            throw Failure::field('/tenant', 'required', 'Name the tenant whose usage you want to read.');
        }
        $tenant = $this->tenants->find($publicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, Scope::USAGE_READ, $tenant->id);
        return $tenant;
    }

    /** @param array<string, mixed> $query */
    private static function string(array $query, string $name): ?string
    {
        $value = $query[$name] ?? null;
        if ($value === null || $value === '') {
            return null;
        }
        if (!is_string($value) && !is_int($value)) {
            throw Failure::field("/$name", 'type', ucfirst($name) . ' must be text.');
        }
        return (string) $value;
    }

    /** @param array<string, mixed> $query */
    private static function day(array $query, string $name): ?string
    {
        $value = self::string($query, $name);
        if ($value === null) {
            return null;
        }
        $parsed = \DateTimeImmutable::createFromFormat('!Y-m-d', $value, new \DateTimeZone('UTC'));
        if ($parsed === false || $parsed->format('Y-m-d') !== $value) {
            throw Failure::field("/$name", 'format', ucfirst($name) . ' is a day like 2026-12-04.');
        }
        return $value;
    }

    private static function encodeCursor(string $day, string $tenantPublicId, int $metricOrder): string
    {
        return rtrim(strtr(base64_encode(substr($day, 0, 10) . '|' . $tenantPublicId . '|' . $metricOrder), '+/', '-_'), '=');
    }

    /** @return array{0: string, 1: string, 2: int} */
    private static function decodeCursor(string $cursor): array
    {
        $raw = base64_decode(strtr($cursor, '-_', '+/'), true);
        if ($raw === false || preg_match('/^(\d{4}-\d{2}-\d{2})\|(tnt_[0-9A-Z]{26})\|(\d{1,2})$/', $raw, $m) !== 1) {
            throw Failure::field('/cursor', 'format', 'The cursor is not one this list gave out.');
        }
        return [$m[1], $m[2], (int) $m[3]];
    }
}
