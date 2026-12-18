<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\Connection;
use Mailkern\Db\Page;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\Kernel\Time;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * DMARC and TLS reports read in (M6.5, work item #455; docs/MAILSERVER.md section 7; migration 0033, the owner's yes
 * to question 653).
 *
 * mk-mail reads each DMARC aggregate report (RFC 9990) and SMTP TLS report (RFC 8460) that arrives as mail in a
 * mailbox, within the limits of mailserver/internal/reportin, and posts its summary here
 * (POST /internal/v1/inbound-reports, ingest). It is kept once per tenant, kind, reporting organisation and report id,
 * and only when it is about one of the tenant's own live domains (a mail domain or a sending domain: the same name, or
 * one under the other); otherwise the answer says why not and nothing is written. Every value is checked again here:
 * mk-mail read it from mail anyone can send.
 *
 * inbound_reports.list and .get (spam:read) show them; the scheduled prune removes rows KEEP_DAYS after they came in.
 */
final class InboundReportService
{
    public const string PREFIX = 'irp';
    public const int MAX_BODY = 524288;
    public const int MAX_ROWS = 500;
    public const int KEEP_DAYS = 400;
    public const int PRUNE_BATCH = 5000;
    public const array KINDS = ['dmarc', 'tlsrpt'];
    /** Why a report was not kept, as the internal API answers it. */
    public const string NOT_LOCAL = 'unknown_mailbox';
    public const string NOT_OWN_DOMAIN = 'not_own_domain';
    public const string REPEAT = 'repeat';

    private const string WORD = '/^[a-z0-9_-]{1,32}$/';
    private const string STORE_ID = '/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/';
    private const int MAX_TOTAL = 1_125_899_906_842_624; // 2^50, as mk-mail bounds it

    public function __construct(
        private readonly Connection $db,
        private readonly TenantRepository $tenants,
        private readonly Clock $clock,
    ) {
    }

    /**
     * One report from mk-mail: the body the internal API checked against its schema, checked again value by value.
     *
     * @return array{kept: bool, reason: ?string}
     */
    public function ingest(\stdClass $body): array
    {
        $report = $body->report;
        \assert($report instanceof \stdClass);
        $r = self::checked($report);
        $tenantId = $this->db->value('SELECT id FROM tenants WHERE mail_store_id = ?', [(string) $body->tenant]);
        $mailboxId = $tenantId === null ? null : $this->db->value('SELECT id FROM mailboxes WHERE tenant_id = ? AND store_id = ? AND deleted_at IS NULL', [$tenantId, (string) $body->mailbox]);
        if ($tenantId === null || $mailboxId === null) {
            return ['kept' => false, 'reason' => self::NOT_LOCAL];
        }
        if (!$this->ownDomain((int) $tenantId, $r['policy_domain'])) {
            return ['kept' => false, 'reason' => self::NOT_OWN_DOMAIN];
        }
        $received = Time::fromApi((string) $body->received_at) ?? throw Failure::field('/received_at', 'format', 'received_at is an RFC 3339 time.');
        $now = $this->clock->now();
        $trace = isset($body->trace_id) && is_string($body->trace_id) && preg_match('/^tr_[A-Z2-7]{26}(\.[1-9][0-9]{0,6})?$/', $body->trace_id) === 1 ? $body->trace_id : null;
        $inserted = $this->db->execute(
            'INSERT IGNORE INTO mail_inbound_reports (public_id, tenant_id, mailbox_id, kind, org_name, report_id, report_key, policy_domain, policy,'
            . ' begin_at, end_at, messages, passed, failed, records, skipped, rows_dropped, summary_rows, trace_id, received_at, created_at)'
            . ' VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)',
            [
                Ids::make(self::PREFIX, $now), $tenantId, $mailboxId, $r['kind'], $r['org_name'], $r['report_id'],
                hash('sha256', $r['org_name'] . "\n" . $r['report_id']), $r['policy_domain'], $r['policy'],
                $r['begin_at'], $r['end_at'], $r['messages'], $r['passed'], $r['failed'], $r['records'], $r['skipped'],
                $r['rows_dropped'], json_encode($r['rows'], JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE),
                $trace, $received, $this->db->format($now),
            ],
        );
        return $inserted > 0 ? ['kept' => true, 'reason' => null] : ['kept' => false, 'reason' => self::REPEAT];
    }

    /**
     * The report's values as they are stored, or a 422 naming the first that is out of its form.
     *
     * @return array{kind: string, org_name: string, report_id: string, policy_domain: string, policy: string, begin_at: string, end_at: string, messages: int, passed: int, failed: int, records: int, skipped: int, rows_dropped: int, rows: list<array<string, int|string>>}
     */
    public static function checked(\stdClass $r): array
    {
        $kind = (string) $r->kind;
        $text = static function (string $field) use ($r): string {
            $v = trim((string) ($r->$field ?? ''));
            if ($v === '' || strlen($v) > 255 || !mb_check_encoding($v, 'UTF-8') || preg_match('/[\x00-\x1f\x7f\x{80}-\x{9f}\x{2028}\x{2029}]/u', $v) === 1) {
                throw Failure::field("/report/$field", 'format', "$field is 1 to 255 printable characters.");
            }
            return $v;
        };
        $count = static function (string $field, int $max) use ($r): int {
            $v = $r->$field ?? null;
            if (!is_int($v) || $v < 0 || $v > $max) {
                throw Failure::field("/report/$field", 'range', "$field is a whole number from 0 to $max.");
            }
            return $v;
        };
        $domain = self::domain((string) $r->domain) ?? throw Failure::field('/report/domain', 'format', 'domain is a domain name.');
        $begin = Time::fromApi((string) $r->begin);
        $end = Time::fromApi((string) $r->end);
        if ($begin === null || $end === null || $end < $begin || strtotime($end . ' UTC') - strtotime($begin . ' UTC') > 366 * 86400) {
            throw Failure::field('/report/end', 'range', 'begin and end are RFC 3339 times, at most a year apart.');
        }
        $policy = (string) ($r->policy ?? '');
        if ($policy !== '' && preg_match('/^[a-z0-9_-]{1,32}(,[a-z0-9_-]{1,32})*$/', $policy) !== 1 || strlen($policy) > 64) {
            throw Failure::field('/report/policy', 'format', 'policy is one or more words, commas between.');
        }
        $messages = $count('messages', self::MAX_TOTAL);
        $passed = $count('passed', self::MAX_TOTAL);
        $failed = $count('failed', self::MAX_TOTAL);
        if ($passed + $failed !== $messages) {
            throw Failure::field('/report/messages', 'range', 'messages is passed plus failed.');
        }
        $rows = [];
        foreach ((array) ($r->rows ?? []) as $i => $row) {
            if (!$row instanceof \stdClass || $i >= self::MAX_ROWS) {
                throw Failure::field("/report/rows/$i", 'format', 'A row is an object; at most ' . self::MAX_ROWS . ' rows.');
            }
            $rows[] = self::row($kind, $row, (int) $i);
        }
        return [
            'kind' => $kind,
            'org_name' => $text('org'),
            'report_id' => $text('report_id'),
            'policy_domain' => $domain,
            'policy' => $policy,
            'begin_at' => substr($begin, 0, 19),
            'end_at' => substr($end, 0, 19),
            'messages' => $messages,
            'passed' => $passed,
            'failed' => $failed,
            'records' => $count('records', 50_000),
            'skipped' => $count('skipped', 50_000),
            'rows_dropped' => $count('rows_dropped', 50_000),
            'rows' => $rows,
        ];
    }

    /** @return array<string, int|string> */
    private static function row(string $kind, \stdClass $row, int $i): array
    {
        $count = $row->count ?? null;
        if (!is_int($count) || $count < 0 || $count > self::MAX_TOTAL) {
            throw Failure::field("/report/rows/$i/count", 'range', 'count is a whole number.');
        }
        $out = ['count' => $count];
        $fields = $kind === 'dmarc'
            ? ['source_ip' => 'ip', 'disposition' => 'word', 'dkim' => 'word', 'spf' => 'word', 'header_from' => 'domain']
            : ['result' => 'word', 'source_ip' => 'ip', 'receiving_mx' => 'domain', 'receiving_ip' => 'ip'];
        foreach ($fields as $name => $form) {
            if (!isset($row->$name)) {
                continue;
            }
            $v = (string) $row->$name;
            $ok = match ($form) {
                'ip' => filter_var($v, FILTER_VALIDATE_IP) !== false,
                'word' => preg_match(self::WORD, $v) === 1,
                'domain' => self::domain($v) === $v,
            };
            if (!$ok) {
                throw Failure::field("/report/rows/$i/$name", 'format', "$name is not in its form.");
            }
            $out[$name] = $v;
        }
        return $out;
    }

    /** A DNS name in lower case without its final dot, at least two labels, or null. */
    public static function domain(string $name): ?string
    {
        $name = rtrim(strtolower(trim($name)), '.');
        if (strlen($name) < 3 || strlen($name) > 253 || preg_match('/^([a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?\.)+[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?$/', $name) !== 1) {
            return null;
        }
        return $name;
    }

    /** Whether the tenant has a live mail or sending domain that is the name, or one under it, or above it. */
    private function ownDomain(int $tenantId, string $domain): bool
    {
        $names = [
            ...$this->db->column('SELECT domain FROM mail_domains WHERE tenant_id = ? AND deleted_at IS NULL', [$tenantId]),
            ...$this->db->column('SELECT domain FROM sending_domains WHERE tenant_id = ? AND deleted_at IS NULL', [$tenantId]),
        ];
        foreach ($names as $own) {
            $own = strtolower((string) $own);
            if ($own === $domain || str_ends_with($own, ".$domain") || str_ends_with($domain, ".$own")) {
                return true;
            }
        }
        return false;
    }

    public function list(Actor $actor, string $tenantPublicId, ?string $kind, int $limit, ?string $cursor): Page
    {
        $tenant = $this->tenant($actor, $tenantPublicId);
        $where = ['r.tenant_id = ?'];
        $params = [$tenant->id];
        if ($kind !== null) {
            $where[] = 'r.kind = ?';
            $params[] = $kind;
        }
        if ($cursor !== null) {
            $where[] = 'r.id < (SELECT c.id FROM mail_inbound_reports c WHERE c.tenant_id = ? AND c.public_id = ?)';
            array_push($params, $tenant->id, $cursor);
        }
        $rows = $this->db->rows(
            'SELECT r.*, m.public_id AS mailbox_public_id, m.address AS mailbox_address FROM mail_inbound_reports r JOIN mailboxes m ON m.id = r.mailbox_id'
            . ' WHERE ' . implode(' AND ', $where) . ' ORDER BY r.id DESC LIMIT ' . ($limit + 1),
            $params,
        );
        $next = null;
        if (count($rows) > $limit) {
            array_pop($rows);
            $next = (string) $rows[count($rows) - 1]['public_id'];
        }
        return new Page(array_map(static fn (array $r): array => self::toApi($tenant->publicId, $r, false), $rows), $next);
    }

    /** @return array<string, mixed> */
    public function get(Actor $actor, string $tenantPublicId, string $reportPublicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId);
        $row = Ids::valid($reportPublicId, self::PREFIX) ? $this->db->row(
            'SELECT r.*, m.public_id AS mailbox_public_id, m.address AS mailbox_address FROM mail_inbound_reports r JOIN mailboxes m ON m.id = r.mailbox_id'
            . ' WHERE r.tenant_id = ? AND r.public_id = ?',
            [$tenant->id, $reportPublicId],
        ) : null;
        if ($row === null) {
            throw Failure::notFound('inbound_report');
        }
        return self::toApi($tenant->publicId, $row, true);
    }

    /** Removes the rows older than KEEP_DAYS, at most PRUNE_BATCH a run; returns how many. */
    public function prune(\DateTimeImmutable $now): int
    {
        $before = $this->db->format($now->modify('-' . self::KEEP_DAYS . ' days'));
        return $this->db->execute('DELETE FROM mail_inbound_reports WHERE created_at < ? ORDER BY created_at LIMIT ' . self::PRUNE_BATCH, [$before]);
    }

    /**
     * @param array<string, mixed> $r a mail_inbound_reports row with the mailbox's public id and address
     * @return array<string, mixed>
     */
    public static function toApi(string $tenantPublicId, array $r, bool $withRows): array
    {
        $out = [
            'id' => (string) $r['public_id'],
            'object' => 'inbound_report',
            'tenant_id' => $tenantPublicId,
            'mailbox_id' => (string) $r['mailbox_public_id'],
            'mailbox_address' => (string) $r['mailbox_address'],
            'kind' => (string) $r['kind'],
            'org_name' => (string) $r['org_name'],
            'report_id' => (string) $r['report_id'],
            'policy_domain' => (string) $r['policy_domain'],
            'policy' => (string) $r['policy'],
            'begin_at' => Time::api((string) $r['begin_at']),
            'end_at' => Time::api((string) $r['end_at']),
            'messages' => (int) $r['messages'],
            'passed' => (int) $r['passed'],
            'failed' => (int) $r['failed'],
            'records' => (int) $r['records'],
            'skipped' => (int) $r['skipped'],
            'rows_dropped' => (int) $r['rows_dropped'],
            'received_at' => Time::api((string) $r['received_at']),
            'created_at' => Time::api((string) $r['created_at']),
        ];
        if ($withRows) {
            $rows = json_decode((string) $r['summary_rows'], true, 4, JSON_THROW_ON_ERROR);
            $out['rows'] = is_array($rows) ? array_values($rows) : [];
        }
        return $out;
    }

    private function tenant(Actor $actor, string $tenantPublicId): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, Scope::SPAM_READ, $tenant->id);
        return $tenant;
    }
}
