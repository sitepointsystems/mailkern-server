<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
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
 * The quarantine digest (M6.4, work item #454; docs/MAILSERVER.md section 4; the owner's yes to question 643).
 *
 * A tenant whose spam policy sets quarantine_digest to daily or weekly gives each mailbox, after each whole UTC day or
 * ISO week (Monday to Sunday) in which mail for it was held, a digest of the messages from that period still held:
 * when, the From address and the envelope sender, the subject (from mk-mail's header summary, made harmless by
 * QuarantineDigest), when it expires, and a link to the Quarantine screen. Mailkern writes the message and mk-mail
 * puts it straight into the mailbox's Inbox (HeldMail digest, POST /internal/v1/quarantine/digest): nothing is sent
 * out, nothing passes the spam filter, nothing counts as sending.
 *
 * Each mailbox and period ends as one mail_quarantine_digests row: sent, or skipped (nothing still held, the mailbox
 * deleted or paused, no room in it). The row keeps a period from being sent twice; the digest's id, derived from the
 * mailbox and the period, keeps a run that died between mk-mail's answer and the row from delivering twice. The last
 * PERIODS_BACK periods are looked at, so a run that was missed catches up. When mk-mail is away or not configured
 * nothing is decided: the next run tries again. Rows hold counts only, never a sender or a subject.
 */
final class QuarantineDigestService
{
    public const string PREFIX = 'qdg';
    public const array FREQUENCIES = ['daily', 'weekly'];
    public const int PERIODS_BACK = 2;
    /** The most digests one run decides: each reads up to MAX_LISTED header summaries from mk-mail. */
    public const int BATCH = 200;

    public function __construct(
        private readonly Connection $db,
        private readonly TenantRepository $tenants,
        private readonly MailTrace $trace,
        private readonly Clock $clock,
        private readonly AuditLog $audit,
        private readonly ?HeldMail $mail,
        private readonly ?string $baseUrl,
    ) {
    }

    /**
     * One run of the scheduled task.
     *
     * @return array{sent: int, skipped: int, waiting: int} waiting is 1 when mk-mail was away and the run stopped
     */
    public function run(\DateTimeImmutable $now): array
    {
        $count = ['sent' => 0, 'skipped' => 0, 'waiting' => 0];
        if ($this->mail === null) {
            return $count;
        }
        $policies = $this->db->rows("SELECT tenant_id, quarantine_digest FROM mail_spam_policies WHERE quarantine_digest IN ('daily', 'weekly') ORDER BY tenant_id");
        foreach ($policies as $p) {
            $tenant = $this->tenants->byId((int) $p['tenant_id']);
            if ($tenant === null || $tenant->isInactive()) {
                continue;
            }
            $frequency = (string) $p['quarantine_digest'];
            for ($back = self::PERIODS_BACK; $back >= 1; $back--) {
                [$start, $end] = self::period($frequency, $now, $back);
                $mailboxes = array_map('intval', $this->db->column(
                    'SELECT DISTINCT q.mailbox_id FROM mail_quarantine q WHERE q.tenant_id = ? AND q.held_at >= ? AND q.held_at < ?'
                    . ' AND NOT EXISTS (SELECT 1 FROM mail_quarantine_digests d WHERE d.mailbox_id = q.mailbox_id AND d.frequency = ? AND d.period_start = ?)'
                    . ' ORDER BY q.mailbox_id',
                    [$tenant->id, self::sql($start), self::sql($end), $frequency, $start->format('Y-m-d')],
                ));
                foreach ($mailboxes as $mailboxId) {
                    if ($count['sent'] + $count['skipped'] >= self::BATCH) {
                        return $count;
                    }
                    $state = $this->digest($tenant, $mailboxId, $frequency, $start, $end, $now);
                    if ($state === null) {
                        $count['waiting'] = 1;
                        return $count;
                    }
                    $count[$state]++;
                }
            }
        }
        return $count;
    }

    /**
     * The whole period $back periods before the one $now is in: a UTC day, or an ISO week from Monday.
     *
     * @return array{0: \DateTimeImmutable, 1: \DateTimeImmutable} its start, and the start of the next
     */
    public static function period(string $frequency, \DateTimeImmutable $now, int $back): array
    {
        $today = $now->setTimezone(new \DateTimeZone('UTC'))->setTime(0, 0);
        if ($frequency === 'weekly') {
            $monday = $today->modify('-' . ((int) $today->format('N') - 1) . ' days');
            $start = $monday->modify('-' . (7 * $back) . ' days');
            return [$start, $start->modify('+7 days')];
        }
        $start = $today->modify("-$back days");
        return [$start, $start->modify('+1 day')];
    }

    /** The store's name for a mailbox's digest of a period: the same on every run, so mk-mail recognises a repeat. */
    public static function digestId(string $tenantStoreId, string $mailboxStoreId, string $frequency, \DateTimeImmutable $start): string
    {
        return substr(hash('sha256', "quarantine-digest\0$tenantStoreId\0$mailboxStoreId\0$frequency\0" . $start->format('Y-m-d')), 0, 32);
    }

    /**
     * The tenant's digests, newest first, or one mailbox's (quarantine:read).
     *
     * @return Page<array<string, mixed>>
     */
    public function list(Actor $actor, string $tenantPublicId, ?string $mailboxPublicId, int $limit, ?string $cursor): Page
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, Scope::QUARANTINE_READ, $tenant->id);
        $where = ['d.tenant_id = ?'];
        $params = [$tenant->id];
        if ($mailboxPublicId !== null) {
            $where[] = 'm.public_id = ?';
            $params[] = $mailboxPublicId;
        }
        if ($cursor !== null) {
            $where[] = 'd.id < (SELECT c.id FROM mail_quarantine_digests c WHERE c.tenant_id = ? AND c.public_id = ?)';
            array_push($params, $tenant->id, $cursor);
        }
        $rows = $this->db->rows(
            'SELECT d.*, m.public_id AS mailbox_public_id, m.address AS mailbox_address FROM mail_quarantine_digests d JOIN mailboxes m ON m.id = d.mailbox_id'
            . ' WHERE ' . implode(' AND ', $where) . ' ORDER BY d.id DESC LIMIT ' . ($limit + 1),
            $params,
        );
        $next = null;
        if (count($rows) > $limit) {
            array_pop($rows);
            $next = (string) $rows[count($rows) - 1]['public_id'];
        }
        return new Page(array_map(static fn (array $r): array => self::toApi($tenant->publicId, $r), $rows), $next);
    }

    /**
     * @param array<string, mixed> $r a mail_quarantine_digests row with the mailbox's public id and address
     * @return array<string, mixed>
     */
    public static function toApi(string $tenantPublicId, array $r): array
    {
        $start = new \DateTimeImmutable((string) $r['period_start'], new \DateTimeZone('UTC'));
        $end = $start->modify($r['frequency'] === 'weekly' ? '+7 days' : '+1 day');
        return [
            'id' => (string) $r['public_id'],
            'object' => 'quarantine_digest',
            'tenant_id' => $tenantPublicId,
            'mailbox_id' => (string) $r['mailbox_public_id'],
            'mailbox_address' => (string) $r['mailbox_address'],
            'frequency' => (string) $r['frequency'],
            'period_start' => $start->format('Y-m-d'),
            'period_end' => $end->modify('-1 day')->format('Y-m-d'),
            'held' => (int) $r['held'],
            'listed' => (int) $r['listed'],
            'state' => (string) $r['state'],
            'note' => (string) $r['note'],
            'created_at' => Time::api((string) $r['created_at']),
        ];
    }

    /** Whether a cursor is one list() returned. */
    public static function validCursor(string $cursor): bool
    {
        return Ids::valid($cursor, self::PREFIX);
    }

    /**
     * Decides one mailbox's digest of one period.
     *
     * @return 'sent'|'skipped'|null null when mk-mail is away or failed: nothing is decided
     */
    private function digest(Tenant $tenant, int $mailboxId, string $frequency, \DateTimeImmutable $start, \DateTimeImmutable $end, \DateTimeImmutable $now): ?string
    {
        $mail = $this->mail;
        $mb = $this->db->row('SELECT m.*, t.mail_store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.id = ? AND m.tenant_id = ?', [$mailboxId, $tenant->id]);
        if ($mail === null || $mb === null) {
            return null;
        }
        $ids = ['tenant' => (string) $mb['mail_store_id'], 'mailbox' => (string) $mb['store_id']];
        $digestId = self::digestId($ids['tenant'], $ids['mailbox'], $frequency, $start);
        $skip = fn (string $note, int $held = 0, int $listed = 0): string => $this->record($tenant, $mb, $frequency, $start, $digestId, $held, $listed, 'skipped', $note, null);
        if ($mb['deleted_at'] !== null) {
            return $skip('The mailbox is deleted.');
        }
        if ($mb['state'] !== 'active') {
            return $skip('The mailbox is paused.');
        }
        $range = [$mailboxId, self::sql($start), self::sql($end)];
        $held = (int) $this->db->value("SELECT COUNT(*) FROM mail_quarantine WHERE mailbox_id = ? AND state = 'held' AND held_at >= ? AND held_at < ?", $range);
        $rows = $this->db->rows(
            "SELECT trace_id, blob_id, held_at, verdict FROM mail_quarantine WHERE mailbox_id = ? AND state = 'held' AND held_at >= ? AND held_at < ? ORDER BY held_at, id LIMIT " . QuarantineDigest::MAX_LISTED,
            $range,
        );
        $senders = $this->trace->senders($tenant->id, array_map(static fn (array $r): string => (string) $r['trace_id'], $rows));
        $days = $tenant->effectiveRetention()['quarantine_days'];
        $utc = new \DateTimeZone('UTC');
        $items = [];
        foreach ($rows as $r) {
            try {
                $answer = $mail->post('headers', $ids + ['blob' => (string) $r['blob_id']]);
            } catch (MailServerUnavailable) {
                return null;
            }
            if ($answer['status'] === 404) {
                $held--; // gone from the store since: the expiry or a removal will mark the row
                continue;
            }
            $h = $answer['status'] === 200 ? $answer['body'] : [];
            $heldAt = new \DateTimeImmutable(substr((string) $r['held_at'], 0, 19), $utc);
            $items[] = [
                'held_at' => $heldAt,
                'expires_at' => $heldAt->modify("+$days days"),
                'sender' => $senders[(string) $r['trace_id']]['sender'] ?? null,
                'from' => is_array($h['from'] ?? null) && is_array($h['from'][0] ?? null) && is_string($h['from'][0]['email'] ?? null) ? $h['from'][0]['email'] : null,
                'subject' => is_string($h['subject'] ?? null) ? $h['subject'] : null,
                // D25: a virus hold is listed as such, without the virus's name
                'virus' => $r['verdict'] === QuarantineService::VERDICT_VIRUS,
            ];
        }
        if ($held <= 0 || $items === []) {
            return $skip('Nothing held then is still held: each message was released, deleted or expired.');
        }
        $link = $this->baseUrl === null ? null
            : $this->baseUrl . '/tenants/' . rawurlencode($tenant->publicId) . '/quarantine?mailbox=' . rawurlencode((string) $mb['public_id']);
        try {
            $message = QuarantineDigest::message([
                'address' => (string) $mb['address'], 'digest_id' => $digestId, 'frequency' => $frequency === 'weekly' ? 'weekly' : 'daily',
                'period_start' => $start, 'period_end' => $end, 'now' => $now, 'held' => $held, 'link' => $link, 'items' => $items,
            ]);
        } catch (\InvalidArgumentException | \LengthException $e) {
            return $skip(mb_substr('The digest could not be written: ' . $e->getMessage(), 0, 255), $held);
        }
        try {
            $answer = $mail->post('digest', $ids + ['digest' => $digestId, 'message' => $message]);
        } catch (MailServerUnavailable) {
            return null;
        }
        $code = is_string($answer['body']['error'] ?? null) ? $answer['body']['error'] : '';
        if ($answer['status'] === 200 && is_int($answer['body']['uid'] ?? null)) {
            $uid = $answer['body']['uid'];
            $note = sprintf('Put into the Inbox: %d of %d held message%s listed.', count($items), $held, $held === 1 ? '' : 's');
            return $this->record($tenant, $mb, $frequency, $start, $digestId, $held, count($items), 'sent', $note, $uid > 0 ? $uid : null);
        }
        if ($answer['status'] === 409 && ($code === 'over_quota' || $code === 'folder_full')) {
            return $skip($code === 'over_quota' ? 'The mailbox had no room for the digest (its quota).' : 'The Inbox holds the most messages it can.', $held);
        }
        if ($answer['status'] === 400) {
            return $skip('The mail server refused the digest as not well formed.', $held);
        }
        return null; // 5xx: the next run tries again
    }

    /**
     * @param array<string, mixed> $mb the mailbox row
     * @return 'sent'|'skipped'
     */
    private function record(Tenant $tenant, array $mb, string $frequency, \DateTimeImmutable $start, string $digestId, int $held, int $listed, string $state, string $note, ?int $uid): string
    {
        $now = $this->clock->now();
        $publicId = Ids::make(self::PREFIX, $now);
        $this->db->execute(
            'INSERT IGNORE INTO mail_quarantine_digests (public_id, tenant_id, mailbox_id, frequency, period_start, digest_id, held, listed, state, note, uid, created_at)'
            . ' VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)',
            [$publicId, $tenant->id, (int) $mb['id'], $frequency, $start->format('Y-m-d'), $digestId, max(0, $held), $listed, $state, $note, $uid, $this->db->format($now)],
        );
        $this->audit->record(Actor::system(), $tenant->id, 'quarantine_digest.' . $state, 'mailbox', (string) $mb['public_id'], [
            'frequency' => $frequency, 'period_start' => $start->format('Y-m-d'), 'held' => max(0, $held), 'listed' => $listed,
        ]);
        return $state === 'sent' ? 'sent' : 'skipped';
    }

    private static function sql(\DateTimeImmutable $t): string
    {
        return $t->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d H:i:s.u');
    }
}
