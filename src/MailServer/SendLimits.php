<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Shared\Crypto\LookupHasher;
use Mailkern\Shared\Email;
use Mailkern\Tenancy\Actor;

/**
 * Per-mailbox send limits and the pause for sending (M2.6, docs/MAILSERVER.md section 6, "Outbound from a compromised
 * mailbox"). They act on what a mailbox submits for recipients on other domains (POST /internal/v1/outbound), on top
 * of the tenant's daily limit and the AnomalyGuard:
 *
 * - at most send_limit_hour recipients per UTC clock hour and send_limit_day per UTC day (default 500 and 2,000). A
 *   submission that does not fit is refused whole, as a temporary failure: the client may try again later;
 * - a mailbox is paused for sending when it is refused for its hourly limit in three clock hours running, or when it
 *   would send to more than 200 recipients it never sent to before in one hour (a recipient is new when no message
 *   from this mailbox to that address is in the ledger). The submission that crosses is refused too;
 * - a paused mailbox still logs in and reads its mail; it sends nothing to other domains until a person resumes it.
 *   The pause is an audit event (mailbox.sending_paused) and its reason is shown on the mailbox. A resume starts the
 *   two pause rules afresh; the limits keep counting.
 *
 * A recipient is counted once per message, when the sending path takes it, suppressed or not. A call the mail server
 * repeats with the same trace id is counted once. Submissions of one mailbox are checked one at a time (the mailbox
 * row is locked), so parallel sessions cannot both pass the last free place.
 */
final class SendLimits
{
    public const int DEFAULT_PER_HOUR = 500;
    public const int DEFAULT_PER_DAY = 2000;
    public const int MAX_PER_HOUR = 10_000;
    public const int MAX_PER_DAY = 100_000;
    /** New recipients in one hour above which the mailbox is paused. */
    public const int NEW_RECIPIENTS_PER_HOUR = 200;
    /** Clock hours running refused for the hourly limit that pause the mailbox. */
    public const int LIMIT_HOURS_TO_PAUSE = 3;

    public function __construct(
        private readonly Connection $db,
        private readonly LookupHasher $hasher,
        private readonly AuditLog $audit,
        private readonly Clock $clock,
    ) {
    }

    /**
     * Inside the caller's transaction: check a submission of $to from the mailbox and count it. Null when it may go;
     * otherwise the refusal, after the pause (if any) and the hour's flags are written. The caller commits either way,
     * and rolls back if the send then fails, which takes the count back with it.
     *
     * @param list<string> $to
     */
    public function take(int $mailboxId, int $tenantId, array $to): ?SendRefusal
    {
        $box = $this->db->row(
            'SELECT public_id, send_limit_hour, send_limit_day, sending_paused_at, sending_paused_reason FROM mailboxes WHERE id = ? FOR UPDATE',
            [$mailboxId],
        );
        if ($box === null) {
            return new SendRefusal(SendRefusal::PAUSED, 'There is no such mailbox.');
        }
        if ($box['sending_paused_at'] !== null) {
            return new SendRefusal(SendRefusal::PAUSED, self::pausedText((string) $box['sending_paused_reason']));
        }
        $hashes = [];
        foreach ($to as $address) {
            $canonical = Email::canonical($address);
            if ($canonical !== null) {
                $hashes[$this->hasher->email($canonical)] = true;
            }
        }
        $count = count($hashes);
        $hour = $this->hourStart();
        $this->db->execute('INSERT IGNORE INTO mailbox_send_hours (tenant_id, mailbox_id, hour_start) VALUES (?, ?, ?)', [$tenantId, $mailboxId, $hour]);
        $this->db->execute('DELETE FROM mailbox_send_hours WHERE mailbox_id = ? AND hour_start < ?', [$mailboxId, $this->hoursAgo(48)]);
        $now = $this->db->row('SELECT recipients, new_recipients FROM mailbox_send_hours WHERE mailbox_id = ? AND hour_start = ?', [$mailboxId, $hour]) ?? [];
        $hourUsed = (int) ($now['recipients'] ?? 0);
        $dayUsed = (int) $this->db->value(
            'SELECT COALESCE(SUM(recipients), 0) FROM mailbox_send_hours WHERE mailbox_id = ? AND hour_start >= ?',
            [$mailboxId, $this->clock->now()->format('Y-m-d') . ' 00:00:00'],
        );
        $perHour = (int) $box['send_limit_hour'];
        $perDay = (int) $box['send_limit_day'];

        if ($hourUsed + $count > $perHour) {
            $this->db->execute('UPDATE mailbox_send_hours SET limit_hit = 1 WHERE mailbox_id = ? AND hour_start = ?', [$mailboxId, $hour]);
            $streak = (int) $this->db->value(
                'SELECT COUNT(*) FROM mailbox_send_hours WHERE mailbox_id = ? AND limit_hit = 1 AND hour_start > ?',
                [$mailboxId, $this->hoursAgo(self::LIMIT_HOURS_TO_PAUSE)],
            );
            if ($streak >= self::LIMIT_HOURS_TO_PAUSE) {
                return $this->pause($mailboxId, $tenantId, (string) $box['public_id'], sprintf(
                    'it reached its limit of %s recipients an hour in %d hours running',
                    number_format($perHour),
                    self::LIMIT_HOURS_TO_PAUSE,
                ));
            }
            return new SendRefusal(SendRefusal::LIMIT, sprintf(
                'This mailbox may send to %s recipients an hour and has sent to %s this hour (UTC). Try again after the full hour.',
                number_format($perHour),
                number_format($hourUsed),
            ));
        }
        if ($dayUsed + $count > $perDay) {
            return new SendRefusal(SendRefusal::LIMIT, sprintf(
                'This mailbox may send to %s recipients a day and has sent to %s today (UTC). Try again after 00:00 UTC.',
                number_format($perDay),
                number_format($dayUsed),
            ));
        }

        $new = $count - count($this->knownRecipients($mailboxId, $tenantId, array_keys($hashes)));
        $newUsed = (int) ($now['new_recipients'] ?? 0);
        if ($newUsed + $new > self::NEW_RECIPIENTS_PER_HOUR) {
            return $this->pause($mailboxId, $tenantId, (string) $box['public_id'], sprintf(
                'it tried to send to more than %d new recipients in one hour',
                self::NEW_RECIPIENTS_PER_HOUR,
            ));
        }
        $this->db->execute(
            'UPDATE mailbox_send_hours SET recipients = recipients + ?, new_recipients = new_recipients + ? WHERE mailbox_id = ? AND hour_start = ?',
            [$count, $new, $mailboxId, $hour],
        );
        return null;
    }

    /**
     * After a person resumed the mailbox (MailboxService, inside its transaction): the hours that led to the pause no
     * longer count towards a new one. The recipients it sent stay counted for the limits.
     */
    public function resumed(int $mailboxId): void
    {
        $this->db->execute('UPDATE mailbox_send_hours SET limit_hit = 0, new_recipients = 0 WHERE mailbox_id = ?', [$mailboxId]);
    }

    /**
     * What a mailbox has used of its limits (M5.3), read only: this UTC hour, this UTC day, and each of the last 24
     * clock hours it sent in (newest first), with whether its hourly limit refused it then. Counted as take() counts.
     *
     * @return array{hour_start: string, hour_recipients: int, hour_new_recipients: int, day_start: string, day_recipients: int, hours: list<array{hour_start: string, recipients: int, new_recipients: int, limit_hit: bool}>}
     */
    public function usage(int $mailboxId): array
    {
        $hour = $this->hourStart();
        $day = $this->clock->now()->format('Y-m-d') . ' 00:00:00';
        $rows = $this->db->rows(
            'SELECT hour_start, recipients, new_recipients, limit_hit FROM mailbox_send_hours WHERE mailbox_id = ? AND hour_start > ? AND hour_start <= ? ORDER BY hour_start DESC',
            [$mailboxId, $this->hoursAgo(24), $hour],
        );
        $hours = array_map(static fn (array $r): array => [
            'hour_start' => (string) $r['hour_start'],
            'recipients' => (int) $r['recipients'],
            'new_recipients' => (int) $r['new_recipients'],
            'limit_hit' => (bool) $r['limit_hit'],
        ], $rows);
        $now = array_values(array_filter($hours, static fn (array $h): bool => $h['hour_start'] === $hour))[0] ?? null;
        $dayRecipients = (int) $this->db->value('SELECT COALESCE(SUM(recipients), 0) FROM mailbox_send_hours WHERE mailbox_id = ? AND hour_start >= ? AND hour_start <= ?', [$mailboxId, $day, $hour]);
        return [
            'hour_start' => $hour,
            'hour_recipients' => $now['recipients'] ?? 0,
            'hour_new_recipients' => $now['new_recipients'] ?? 0,
            'day_start' => $day,
            'day_recipients' => $dayRecipients,
            'hours' => $hours,
        ];
    }

    public static function pausedText(string $reason): string
    {
        return 'This mailbox is paused for sending' . ($reason !== '' ? ': ' . $reason : '') . '. A person who manages the tenant\'s mailboxes can resume it.';
    }

    private function pause(int $mailboxId, int $tenantId, string $publicId, string $reason): SendRefusal
    {
        $this->db->execute(
            'UPDATE mailboxes SET sending_paused_at = ?, sending_paused_reason = ?, version = version + 1, updated_at = ? WHERE id = ? AND sending_paused_at IS NULL',
            [$this->db->now(), $reason, $this->db->now(), $mailboxId],
        );
        $this->audit->record(Actor::system(), $tenantId, 'mailbox.sending_paused', 'mailbox', $publicId, ['reason' => $reason]);
        return new SendRefusal(SendRefusal::PAUSED, self::pausedText($reason));
    }

    /**
     * The recipient hashes this mailbox has sent to before, as far as the ledger still holds them.
     *
     * @param list<string> $hashes
     * @return list<string>
     */
    private function knownRecipients(int $mailboxId, int $tenantId, array $hashes): array
    {
        if ($hashes === []) {
            return [];
        }
        $marks = implode(',', array_fill(0, count($hashes), '?'));
        return array_map('strval', $this->db->column(
            "SELECT DISTINCT to_email_hash FROM messages WHERE tenant_id = ? AND to_email_hash IN ($marks) AND created_by_type = ? AND created_by_id = ?",
            [$tenantId, ...$hashes, Actor::MAILBOX, $mailboxId],
        ));
    }

    private function hourStart(): string
    {
        return $this->clock->now()->format('Y-m-d H:00:00');
    }

    private function hoursAgo(int $hours): string
    {
        return $this->clock->now()->modify("-$hours hours")->format('Y-m-d H:00:00');
    }
}
