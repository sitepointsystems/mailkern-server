<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Db\Page;
use Mailkern\Domains\Dns\DnsLookupFailed;
use Mailkern\Domains\Dns\DnsResolver;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\Kernel\Time;
use Mailkern\Messages\MessageService;
use Mailkern\Shared\Email;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenancy\SendingPolicy;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * DMARC aggregate reports out (M5.6, work item #449; docs/MAILSERVER.md section 7; question 591, answered by Nexus under the overnight delegation).
 *
 * A tenant that turned dmarc_reports on (its spam policy) reports on the mail its own mailboxes received: for each of
 * the last DAYS_BACK whole UTC days, its mail trace's dmarc events are counted per policy domain (DmarcAggregate), and
 * each policy domain gets one report, gzipped RFC 9990 XML, sent to the mailto addresses of its record's rua tag
 * (DmarcRua: at most two, an address outside the domain only when it publishes <domain>._report._dmarc.<its domain>,
 * a size limit honoured). Mailkern has no mail of its own, so the report goes through the tenant's own SES from
 * dmarc-reports@ its oldest verified sending domain, exactly as notices do (NoticeEmailHandler): in its ledger,
 * counted in its usage, never to a suppressed address.
 *
 * Each policy domain and day ends as one mail_dmarc_reports row: sent, skipped (no rua, no destination that accepts,
 * the tenant cannot send) or failed (DNS gave no answer until the day was FAIL_AFTER old; until then the next run
 * tries again). The row is what keeps a day from being reported twice; the submission's idempotency key keeps a run
 * that died between sending and writing the row from sending twice. Rows hold domains and counts only.
 *
 * Limits: MAX_MESSAGES messages a tenant and day are read (the rest is not reported, and the note says so),
 * DmarcAggregate::MAX_RECORDS rows a report, MAX_GZIP bytes a report, BATCH reports sent a run.
 */
final class DmarcReportService
{
    public const string PREFIX = 'dmr';
    public const string FROM_LOCAL = 'dmarc-reports';
    public const int DAYS_BACK = 2;
    public const int BATCH = 50;
    public const int MAX_MESSAGES = 100_000;
    public const int MAX_GZIP = 5 * 1024 * 1024;
    /** A day whose DNS lookups still fail this long after it ended is given up: failed. */
    public const int FAIL_AFTER_SECONDS = 30 * 3600;
    private const int PAGE = 500;

    public function __construct(
        private readonly Connection $db,
        private readonly TenantRepository $tenants,
        private readonly MessageService $messages,
        private readonly DnsResolver $dns,
        private readonly Clock $clock,
        private readonly AuditLog $audit,
    ) {
    }

    /**
     * One run of the scheduled task: the whole days not yet reported, for every tenant that reports.
     *
     * @return array{sent: int, skipped: int, failed: int, waiting: int}
     */
    public function run(\DateTimeImmutable $now): array
    {
        $count = ['sent' => 0, 'skipped' => 0, 'failed' => 0, 'waiting' => 0];
        $utc = $now->setTimezone(new \DateTimeZone('UTC'));
        $today = $utc->setTime(0, 0);
        $ids = array_map('intval', $this->db->column('SELECT tenant_id FROM mail_spam_policies WHERE dmarc_reports = 1 ORDER BY tenant_id'));
        foreach ($ids as $tenantId) {
            $tenant = $this->tenants->byId($tenantId);
            if ($tenant === null) {
                continue;
            }
            for ($back = self::DAYS_BACK; $back >= 1; $back--) {
                $day = $today->modify("-$back days");
                $this->day($tenant, $day, $utc, $count);
                if ($count['sent'] >= self::BATCH) {
                    return $count;
                }
            }
        }
        return $count;
    }

    /**
     * The tenant's reports, newest first (spam:read).
     */
    public function list(Actor $actor, string $tenantPublicId, int $limit, ?string $cursor): Page
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SPAM_READ);
        $params = [$tenant->id];
        $where = 'tenant_id = ?';
        if ($cursor !== null) {
            if (!Ids::valid($cursor, self::PREFIX)) {
                throw Failure::field('/cursor', 'format', 'cursor is the next_cursor of the previous page.');
            }
            $where .= ' AND id < (SELECT c.id FROM mail_dmarc_reports c WHERE c.tenant_id = ? AND c.public_id = ?)';
            array_push($params, $tenant->id, $cursor);
        }
        $rows = $this->db->rows("SELECT * FROM mail_dmarc_reports WHERE $where ORDER BY id DESC LIMIT " . ($limit + 1), $params);
        $next = null;
        if (count($rows) > $limit) {
            array_pop($rows);
            $next = (string) $rows[count($rows) - 1]['public_id'];
        }
        return new Page(array_map(fn (array $r): array => self::toApi($tenant->publicId, $r), $rows), $next);
    }

    /**
     * @param array<string, mixed> $r a mail_dmarc_reports row
     * @return array<string, mixed>
     */
    public static function toApi(string $tenantPublicId, array $r): array
    {
        return [
            'id' => (string) $r['public_id'],
            'object' => 'dmarc_report',
            'tenant_id' => $tenantPublicId,
            'policy_domain' => (string) $r['policy_domain'],
            'day' => (string) $r['day'],
            'report_id' => (string) $r['report_id'],
            'messages' => (int) $r['messages'],
            'records' => (int) $r['records'],
            'recipients' => (int) $r['recipients'],
            'state' => (string) $r['state'],
            'note' => (string) $r['note'],
            'submission_id' => $r['submission_id'] === null ? null : (string) $r['submission_id'],
            'created_at' => Time::api((string) $r['created_at']),
        ];
    }

    /** @param array{sent: int, skipped: int, failed: int, waiting: int} $count */
    private function day(Tenant $tenant, \DateTimeImmutable $day, \DateTimeImmutable $now, array &$count): void
    {
        $date = $day->format('Y-m-d');
        $done = array_flip(array_map('strval', $this->db->column('SELECT policy_domain FROM mail_dmarc_reports WHERE tenant_id = ? AND day = ?', [$tenant->id, $date])));
        [$aggregates, $truncated] = $this->aggregate($tenant->id, $day);
        $giveUp = $now->getTimestamp() - $day->modify('+1 day')->getTimestamp() >= self::FAIL_AFTER_SECONDS;
        foreach ($aggregates as $domain => $agg) {
            if (isset($done[$domain]) || $agg->published === null) {
                continue;
            }
            if ($count['sent'] >= self::BATCH) {
                return;
            }
            try {
                $outcome = $this->report($tenant, $agg, $day, $truncated);
            } catch (DnsLookupFailed) {
                if (!$giveUp) {
                    $count['waiting']++;
                    continue;
                }
                $outcome = ['state' => 'failed', 'note' => 'DNS gave no answer for the reporting addresses until the day was too old.', 'recipients' => 0, 'submission' => null];
            }
            $this->record($tenant, $agg, $day, $outcome);
            $count[$outcome['state']]++;
        }
    }

    /**
     * The day's messages counted per policy domain.
     *
     * @return array{0: array<string, DmarcAggregate>, 1: bool} the aggregates, and whether MAX_MESSAGES cut the day short
     */
    private function aggregate(int $tenantId, \DateTimeImmutable $day): array
    {
        $from = $day->format('Y-m-d H:i:s');
        $to = $day->modify('+1 day')->format('Y-m-d H:i:s');
        $out = [];
        $read = 0;
        $after = '';
        while (true) {
            $page = $this->db->rows(
                "SELECT trace_id, data FROM mail_trace_events WHERE tenant_id = ? AND event = 'dmarc' AND at >= ? AND at < ? AND trace_id > ? ORDER BY trace_id LIMIT " . self::PAGE,
                [$tenantId, $from, $to, $after],
            );
            if ($page === []) {
                return [$out, false];
            }
            $after = (string) $page[count($page) - 1]['trace_id'];
            $traces = array_map(static fn (array $r): string => (string) $r['trace_id'], $page);
            $context = $this->context($tenantId, $traces);
            foreach ($page as $r) {
                if ($read >= self::MAX_MESSAGES) {
                    return [$out, true];
                }
                $read++;
                $trace = (string) $r['trace_id'];
                $dmarc = self::decode((string) $r['data']);
                $c = $context[$trace] ?? [];
                $ip = $context[self::connectionOf($trace)]['connected']['remote_ip'] ?? null;
                if (!is_array($dmarc['results'] ?? null) || !is_string($ip)) {
                    continue;
                }
                $verdict = $c['spam_verdict']['outcome'] ?? null;
                foreach ($dmarc['results'] as $result) {
                    $domain = is_array($result) ? DmarcAggregate::reportable($result) : null;
                    if ($domain === null) {
                        continue;
                    }
                    $out[$domain] ??= new DmarcAggregate($domain);
                    $out[$domain]->add($result, $ip, $c['spf'] ?? null, $c['dkim'] ?? null, is_string($verdict) ? $verdict : null, isset($c['rejected']));
                }
            }
            if (count($page) < self::PAGE) {
                return [$out, false];
            }
        }
    }

    /**
     * The other events of these messages, and their connections' connected events, by trace id and event name.
     *
     * @param list<string> $traces
     * @return array<string, array<string, array<string, mixed>>>
     */
    private function context(int $tenantId, array $traces): array
    {
        $out = [];
        $in = implode(',', array_fill(0, count($traces), '?'));
        foreach ($this->db->rows(
            "SELECT trace_id, event, data FROM mail_trace_events WHERE tenant_id = ? AND trace_id IN ($in) AND event IN ('spf', 'dkim', 'spam_verdict', 'rejected')",
            [$tenantId, ...$traces],
        ) as $r) {
            $out[(string) $r['trace_id']][(string) $r['event']] = self::decode((string) $r['data']);
        }
        $connections = array_values(array_unique(array_map(self::connectionOf(...), $traces)));
        $in = implode(',', array_fill(0, count($connections), '?'));
        foreach ($this->db->rows(
            "SELECT trace_id, data FROM mail_trace_events WHERE tenant_id = ? AND trace_id IN ($in) AND event = 'connected'",
            [$tenantId, ...$connections],
        ) as $r) {
            $out[(string) $r['trace_id']]['connected'] = self::decode((string) $r['data']);
        }
        return $out;
    }

    /** @return array<string, mixed> */
    private static function decode(string $json): array
    {
        try {
            $v = json_decode($json, true, 16, JSON_THROW_ON_ERROR);
        } catch (\JsonException) {
            return [];
        }
        return is_array($v) ? $v : [];
    }

    private static function connectionOf(string $trace): string
    {
        $dot = strpos($trace, '.');
        return $dot === false ? $trace : substr($trace, 0, $dot);
    }

    /**
     * Sends one report, or says why not.
     *
     * @return array{state: 'sent'|'skipped'|'failed', note: string, recipients: int, submission: ?string}
     * @throws DnsLookupFailed when a lookup got no answer: the next run tries again
     */
    private function report(Tenant $tenant, DmarcAggregate $agg, \DateTimeImmutable $day, bool $truncated): array
    {
        $skip = static fn (string $note): array => ['state' => 'skipped', 'note' => $note, 'recipients' => 0, 'submission' => null];
        if ($tenant->isInactive()) {
            return $skip('The tenant is deleted.');
        }
        $policy = SendingPolicy::for($tenant);
        if (!$policy->allowed) {
            return $skip(mb_substr('The tenant may not send now (' . (string) $policy->reason . ').', 0, 255));
        }
        $sendingDomain = $this->db->value("SELECT domain FROM sending_domains WHERE tenant_id = ? AND deleted_at IS NULL AND state = 'verified' ORDER BY id LIMIT 1", [$tenant->id]);
        if (!is_string($sendingDomain) || $sendingDomain === '') {
            return $skip("The tenant's own sending is not set up: it has no verified sending domain.");
        }
        $record = DmarcRua::record($this->dns->lookup('_dmarc.' . $agg->policyDomain, 'TXT'));
        $destinations = $record === null ? [] : DmarcRua::parse($record);
        if ($destinations === []) {
            return $skip("The domain's DMARC record asks for no aggregate reports by mail (no rua mailto address).");
        }
        $accepted = [];
        foreach ($destinations as $d) {
            $destDomain = Email::domain($d['address']);
            if (DmarcRua::internal($agg->policyDomain, $destDomain)
                || DmarcRua::accepts($this->dns->lookup(DmarcRua::verificationName($agg->policyDomain, $destDomain), 'TXT'))) {
                $accepted[] = $d;
            }
        }
        if ($accepted === []) {
            return $skip("The reporting addresses are outside the domain, and none publishes a _report._dmarc record that takes its reports.");
        }

        $begin = $day;
        $end = $day->modify('+1 day')->modify('-1 second');
        $reportId = self::reportId($tenant, $agg->policyDomain, $day);
        $from = self::FROM_LOCAL . '@' . $sendingDomain;
        $xml = $agg->xml($sendingDomain, $from, $reportId, $begin, $end);
        $gz = gzencode($xml, 9);
        if ($gz === false || strlen($gz) > self::MAX_GZIP) {
            return $skip('The report is larger than ' . (self::MAX_GZIP >> 20) . ' MB compressed.');
        }
        $to = array_values(array_map(
            static fn (array $d): string => $d['address'],
            array_filter($accepted, static fn (array $d): bool => $d['max_bytes'] === null || $d['max_bytes'] >= strlen($gz)),
        ));
        if ($to === []) {
            return $skip('The report is larger than every reporting address takes.');
        }
        $filename = sprintf('%s!%s!%d!%d!%s.xml.gz', $sendingDomain, $agg->policyDomain, $begin->getTimestamp(), $end->getTimestamp(), $reportId);
        $subject = sprintf('Report Domain: %s Submitter: %s Report-ID: <%s>', $agg->policyDomain, $sendingDomain, $reportId);
        try {
            $result = $this->messages->sendMime(Actor::system(), $tenant->publicId, [
                'from' => $from,
                'to' => $to,
                'raw' => self::mime($from, $to, $subject, $filename, $gz, $agg, $sendingDomain, $day),
            ], 'dmarc-' . $reportId);
        } catch (Failure $f) {
            return $skip(mb_substr('The report was refused: ' . $f->getMessage(), 0, 255));
        }
        $note = sprintf('Sent to %d address%s from %s.', count($to), count($to) === 1 ? '' : 'es', $from);
        if ($truncated) {
            $note .= ' Only the first ' . self::MAX_MESSAGES . ' messages of the day were read.';
        }
        if ($agg->overflow > 0) {
            $note .= " {$agg->overflow} messages beyond the report's rows were left out.";
        }
        return ['state' => 'sent', 'note' => mb_substr($note, 0, 255), 'recipients' => count($to), 'submission' => $result['submission_id']];
    }

    /** A report id the same for the same tenant, domain and day, so a repeated run is recognised. */
    public static function reportId(Tenant $tenant, string $policyDomain, \DateTimeImmutable $day): string
    {
        return 'mk' . $day->format('Ymd') . '.' . substr(hash('sha256', $tenant->publicId . "\0" . $policyDomain . "\0" . $day->format('Y-m-d')), 0, 24);
    }

    /** @param list<string> $to */
    private static function mime(string $from, array $to, string $subject, string $filename, string $gz, DmarcAggregate $agg, string $org, \DateTimeImmutable $day): string
    {
        $boundary = '=_mk_' . bin2hex(random_bytes(12));
        $text = "This is a DMARC aggregate report (RFC 9990) from $org for {$agg->policyDomain}, covering "
            . $day->format('Y-m-d') . " (UTC): {$agg->messages} message" . ($agg->messages === 1 ? '' : 's') . ".\r\n"
            . "The report is attached as gzipped XML.\r\n";
        return 'From: ' . $from . "\r\n"
            . 'To: ' . implode(', ', $to) . "\r\n"
            . 'Subject: ' . $subject . "\r\n"
            . "MIME-Version: 1.0\r\n"
            . 'Content-Type: multipart/mixed; boundary="' . $boundary . "\"\r\n"
            . "\r\n"
            . '--' . $boundary . "\r\n"
            . "Content-Type: text/plain; charset=us-ascii\r\n"
            . "Content-Transfer-Encoding: 7bit\r\n"
            . "\r\n"
            . $text
            . '--' . $boundary . "\r\n"
            . 'Content-Type: application/gzip; name="' . $filename . "\"\r\n"
            . 'Content-Disposition: attachment; filename="' . $filename . "\"\r\n"
            . "Content-Transfer-Encoding: base64\r\n"
            . "\r\n"
            . chunk_split(base64_encode($gz), 76, "\r\n")
            . '--' . $boundary . "--\r\n";
    }

    /** @param array{state: string, note: string, recipients: int, submission: ?string} $outcome */
    private function record(Tenant $tenant, DmarcAggregate $agg, \DateTimeImmutable $day, array $outcome): void
    {
        $now = $this->clock->now();
        $publicId = Ids::make(self::PREFIX, $now);
        $this->db->execute(
            'INSERT IGNORE INTO mail_dmarc_reports (public_id, tenant_id, policy_domain, day, report_id, messages, records, recipients, state, note, submission_id, created_at)'
            . ' VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)',
            [$publicId, $tenant->id, $agg->policyDomain, $day->format('Y-m-d'), self::reportId($tenant, $agg->policyDomain, $day), $agg->messages,
                count($agg->records()), $outcome['recipients'], $outcome['state'], $outcome['note'], $outcome['submission'], $this->db->format($now)],
        );
        $this->audit->record(Actor::system(), $tenant->id, 'dmarc_report.' . $outcome['state'], 'dmarc_report', $publicId, [
            'policy_domain' => $agg->policyDomain, 'day' => $day->format('Y-m-d'), 'messages' => $agg->messages, 'recipients' => $outcome['recipients'],
        ]);
    }

    /** The tenant in the path, if the actor reaches it (404 otherwise), and the scope there (403). */
    private function tenant(Actor $actor, string $tenantPublicId, string $scope): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        return $tenant;
    }
}
