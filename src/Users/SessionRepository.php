<?php

declare(strict_types=1);

namespace Mailkern\Users;

use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Ids;

final class SessionRepository
{
    public const string PREFIX = 'ses';

    public function __construct(private readonly Connection $db, private readonly Clock $clock)
    {
    }

    public function create(int $userId, string $tokenHash, string $ip, string $userAgent, \DateTimeImmutable $expiresAt, ?int $viewAsId = null): Session
    {
        $now = $this->db->now();
        $id = $this->db->insert('sessions', [
            'public_id' => Ids::make(self::PREFIX, $this->clock->now()),
            'user_id' => $userId,
            'view_as_id' => $viewAsId,
            'token_hash' => $tokenHash,
            'ip' => substr($ip, 0, 45),
            'user_agent' => mb_substr($userAgent, 0, 255),
            'created_at' => $now,
            'last_seen_at' => $now,
            'expires_at' => $this->db->format($expiresAt),
        ]);
        return Session::fromRow((array) $this->db->row('SELECT * FROM sessions WHERE id = ?', [$id]));
    }

    /** A session that has not expired, by the hash of its token. */
    public function liveByTokenHash(string $hash): ?Session
    {
        $row = $this->db->row('SELECT * FROM sessions WHERE token_hash = ? AND expires_at > ?', [$hash, $this->db->now()]);
        return $row === null ? null : Session::fromRow($row);
    }

    public function forUser(int $userId, string $publicId): ?Session
    {
        $row = $this->db->row('SELECT * FROM sessions WHERE user_id = ? AND public_id = ?', [$userId, $publicId]);
        return $row === null ? null : Session::fromRow($row);
    }

    /** @return list<Session> newest first, expired ones left out */
    public function listForUser(int $userId): array
    {
        return array_map(
            static fn (array $r): Session => Session::fromRow($r),
            $this->db->rows('SELECT * FROM sessions WHERE user_id = ? AND expires_at > ? ORDER BY public_id DESC', [$userId, $this->db->now()]),
        );
    }

    public function countForUser(int $userId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM sessions WHERE user_id = ?', [$userId]);
    }

    public function touch(int $id): void
    {
        $now = $this->db->now();
        $this->db->execute('UPDATE sessions SET last_seen_at = ? WHERE id = ? AND last_seen_at < ? - INTERVAL 1 MINUTE', [$now, $id, $now]);
    }

    public function delete(int $id): void
    {
        $this->db->execute('DELETE FROM sessions WHERE id = ?', [$id]);
    }

    public function deleteAllForUser(int $userId): int
    {
        return $this->db->execute('DELETE FROM sessions WHERE user_id = ?', [$userId]);
    }

    public function deleteExpired(): int
    {
        return $this->db->execute('DELETE FROM sessions WHERE expires_at <= ?', [$this->db->now()]);
    }
}
