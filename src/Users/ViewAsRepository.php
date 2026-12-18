<?php

declare(strict_types=1);

namespace Mailkern\Users;

use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Ids;

/** The view_as rows (work item #334); see Mailkern\Auth\ViewAs for the rules. */
final class ViewAsRepository
{
    public const string PREFIX = 'vas';

    public function __construct(private readonly Connection $db, private readonly Clock $clock)
    {
    }

    /** @return array{id: int, public_id: string} */
    public function create(int $operatorUserId, int $operatorSessionId, int $targetUserId, string $ticketHash, \DateTimeImmutable $ticketExpiresAt, string $ip): array
    {
        $publicId = Ids::make(self::PREFIX, $this->clock->now());
        $id = $this->db->insert('view_as', [
            'public_id' => $publicId,
            'operator_user_id' => $operatorUserId,
            'operator_session_id' => $operatorSessionId,
            'target_user_id' => $targetUserId,
            'ticket_hash' => $ticketHash,
            'ticket_expires_at' => $this->db->format($ticketExpiresAt),
            'ip' => substr($ip, 0, 45),
            'created_at' => $this->db->now(),
        ]);
        return ['id' => $id, 'public_id' => $publicId];
    }

    /** @return array<string, mixed>|null an unused ticket that has not expired, locked */
    public function lockByTicket(string $ticketHash): ?array
    {
        return $this->db->row('SELECT * FROM view_as WHERE ticket_hash = ? AND started_at IS NULL AND ticket_expires_at > ? FOR UPDATE', [$ticketHash, $this->db->now()]);
    }

    /** @return array<string, mixed>|null */
    public function lock(int $id): ?array
    {
        return $this->db->row('SELECT * FROM view_as WHERE id = ? FOR UPDATE', [$id]);
    }

    public function markStarted(int $id, int $sessionId, \DateTimeImmutable $expiresAt): void
    {
        $this->db->execute('UPDATE view_as SET ticket_hash = NULL, session_id = ?, started_at = ?, expires_at = ? WHERE id = ?', [$sessionId, $this->db->now(), $this->db->format($expiresAt), $id]);
    }

    public function markEnded(int $id, string $reason): void
    {
        $this->db->execute('UPDATE view_as SET ended_at = ?, end_reason = ? WHERE id = ? AND ended_at IS NULL', [$this->db->now(), $reason, $id]);
    }

    /** @return list<int> started view-as rows past their time limit that have not been ended */
    public function expiredOpen(): array
    {
        return array_map('intval', array_column($this->db->rows('SELECT id FROM view_as WHERE started_at IS NOT NULL AND ended_at IS NULL AND expires_at <= ?', [$this->db->now()]), 'id'));
    }

    /** @return list<int> started view-as rows of the user (as the one viewed) that have not been ended */
    public function openForTarget(int $userId): array
    {
        return array_map('intval', array_column($this->db->rows('SELECT id FROM view_as WHERE target_user_id = ? AND started_at IS NOT NULL AND ended_at IS NULL', [$userId]), 'id'));
    }

    /**
     * Who is viewing as whom through a session: the banner and the actor's label.
     *
     * @return array{id: string, operator_id: int, operator_public_id: string, operator_email: string, expires_at: string}|null
     */
    public function info(int $id): ?array
    {
        $row = $this->db->row(
            'SELECT v.public_id, v.operator_user_id, v.expires_at, u.public_id AS operator_public_id, u.email AS operator_email FROM view_as v JOIN users u ON u.id = v.operator_user_id WHERE v.id = ? AND v.ended_at IS NULL',
            [$id],
        );
        if ($row === null) {
            return null;
        }
        return [
            'id' => (string) $row['public_id'],
            'operator_id' => (int) $row['operator_user_id'],
            'operator_public_id' => (string) $row['operator_public_id'],
            'operator_email' => (string) $row['operator_email'],
            'expires_at' => (string) $row['expires_at'],
        ];
    }

    /** The running view-as behind a session of the user viewed, or null. */
    public function idForSession(int $sessionId): ?int
    {
        $id = $this->db->value('SELECT id FROM view_as WHERE session_id = ? AND ended_at IS NULL', [$sessionId]);
        return $id === null ? null : (int) $id;
    }

    /** View-as rows in which the user was the operator or the one viewed. */
    public function countForUser(int $userId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM view_as WHERE operator_user_id = ? OR target_user_id = ?', [$userId, $userId]);
    }
}
