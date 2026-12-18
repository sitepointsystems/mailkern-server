<?php

declare(strict_types=1);

namespace Mailkern\Feedback;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\SesConnections\ConnectionState;
use Mailkern\Tenancy\Actor;

/**
 * Pauses an SES connection before its account's reputation is ruined. Adapted from HeySender
 * (Delivery/Feedback/AnomalyGuard, commit 8e7b90f): HeySender pauses a sender profile; Mailkern's sending
 * domains have no paused state (slice 7) and SES judges the account, so the guard pauses the connection,
 * with its reason, and every domain on it waits. A person resumes it by unticking *Paused* on the edit form.
 *
 * The window is the last 24 hours, capped at the most recent 1,000 messages SES accepted. Mailbox providers
 * act at roughly a 0.3 % complaint rate; pausing at 0.1 % leaves room to fix the list. A 5 % hard-bounce rate
 * means the list was not cleaned. At least 50 accepted messages are needed before a rate is trusted, so one
 * bounce on a test send never pauses.
 */
final class AnomalyGuard
{
    public const float COMPLAINT_RATE_LIMIT = 0.001;
    public const float HARD_BOUNCE_RATE_LIMIT = 0.05;
    public const int MIN_SAMPLE = 50;
    public const int WINDOW_MESSAGES = 1000;
    private const array SENT_STATES = ['accepted', 'delivered', 'delayed', 'soft_bounced', 'hard_bounced', 'complained', 'rejected'];

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly AuditLog $audit,
    ) {
    }

    /** @return array{sent: int, delivered: int, delayed: int, soft_bounced: int, hard_bounced: int, complained: int, rejected: int, complaint_rate: float, hard_bounce_rate: float} */
    public function health(int $connectionId): array
    {
        $since = $this->db->format($this->clock->now()->modify('-24 hours'));
        $in = "'" . implode("','", self::SENT_STATES) . "'";
        $states = $this->db->column(
            "SELECT state FROM messages WHERE ses_connection_id = ? AND accepted_at >= ? AND state IN ($in) ORDER BY id DESC LIMIT " . self::WINDOW_MESSAGES,
            [$connectionId, $since],
        );
        $counts = ['sent' => count($states), 'delivered' => 0, 'delayed' => 0, 'soft_bounced' => 0, 'hard_bounced' => 0, 'complained' => 0, 'rejected' => 0];
        foreach ($states as $state) {
            if (isset($counts[(string) $state])) {
                $counts[(string) $state]++;
            }
        }
        $sent = max(1, $counts['sent']);
        return $counts + ['complaint_rate' => round($counts['complained'] / $sent, 5), 'hard_bounce_rate' => round($counts['hard_bounced'] / $sent, 5)];
    }

    /** The reason to pause at these numbers, or null. A pure rule, tested on its own. @param array{sent: int, complaint_rate: float, hard_bounce_rate: float} $health */
    public static function reasonToPause(array $health): ?string
    {
        if ($health['sent'] < self::MIN_SAMPLE) {
            return null;
        }
        if ($health['complaint_rate'] > self::COMPLAINT_RATE_LIMIT) {
            return sprintf('Paused by Mailkern: the complaint rate was %.2f%% over the last %d messages, above the %.1f%% safety limit.', $health['complaint_rate'] * 100, $health['sent'], self::COMPLAINT_RATE_LIMIT * 100);
        }
        if ($health['hard_bounce_rate'] > self::HARD_BOUNCE_RATE_LIMIT) {
            return sprintf('Paused by Mailkern: the hard bounce rate was %.1f%% over the last %d messages, above the %d%% safety limit.', $health['hard_bounce_rate'] * 100, $health['sent'], (int) (self::HARD_BOUNCE_RATE_LIMIT * 100));
        }
        return null;
    }

    /** Re-evaluate a connection after a bounce or complaint. Returns true when it was paused now. */
    public function evaluate(int $connectionId): bool
    {
        $connection = $this->db->row('SELECT id, public_id, tenant_id, paused, deleted_at FROM ses_connections WHERE id = ?', [$connectionId]);
        if ($connection === null || (bool) $connection['paused'] || $connection['deleted_at'] !== null) {
            return false;
        }
        $health = $this->health($connectionId);
        $reason = self::reasonToPause($health);
        if ($reason === null) {
            return false;
        }
        $stateReason = mb_substr($reason . ' Nothing is sent through this connection until someone resumes it: edit it and untick Paused once the list is cleaned.', 0, 500);
        return $this->db->transaction(function () use ($connection, $connectionId, $reason, $stateReason, $health): bool {
            $changed = $this->db->execute(
                'UPDATE ses_connections SET paused = 1, paused_reason = ?, state = ?, state_reason = ?, version = version + 1, updated_at = ? WHERE id = ? AND paused = 0 AND deleted_at IS NULL',
                [mb_substr($reason, 0, 500), ConnectionState::PAUSED, $stateReason, $this->db->now(), $connectionId],
            );
            if ($changed !== 1) {
                return false;
            }
            $this->audit->record(Actor::system(), (int) $connection['tenant_id'], 'ses_connection.auto_paused', 'ses_connection', (string) $connection['public_id'], ['reason' => $reason, 'health' => $health]);
            return true;
        });
    }
}
