<?php

declare(strict_types=1);

namespace Mailkern\Users;

use Mailkern\Db\Connection;

/**
 * The stored side of set-password links: one row per user, holding only the HMAC of the token and when
 * it expires. See Mailkern\Auth\SetPasswordLinks for the rules.
 */
final class PasswordTokenRepository
{
    public function __construct(private readonly Connection $db)
    {
    }

    /** Replaces the user's link, so an earlier one stops working. */
    public function replace(int $userId, string $tokenHash, \DateTimeImmutable $expiresAt): void
    {
        $this->db->execute('DELETE FROM password_tokens WHERE user_id = ?', [$userId]);
        $this->db->insert('password_tokens', [
            'user_id' => $userId,
            'token_hash' => $tokenHash,
            'created_at' => $this->db->now(),
            'expires_at' => $this->db->format($expiresAt),
        ]);
    }

    /**
     * The row behind a token hash, locked, whether expired or not.
     *
     * @return array{id: int, user_id: int, expires_at: string}|null
     */
    public function lockByHash(string $tokenHash): ?array
    {
        $row = $this->db->row('SELECT id, user_id, expires_at FROM password_tokens WHERE token_hash = ? FOR UPDATE', [$tokenHash]);
        return $row === null ? null : ['id' => (int) $row['id'], 'user_id' => (int) $row['user_id'], 'expires_at' => (string) $row['expires_at']];
    }

    /** @return array{id: int, user_id: int, expires_at: string}|null */
    public function byHash(string $tokenHash): ?array
    {
        $row = $this->db->row('SELECT id, user_id, expires_at FROM password_tokens WHERE token_hash = ?', [$tokenHash]);
        return $row === null ? null : ['id' => (int) $row['id'], 'user_id' => (int) $row['user_id'], 'expires_at' => (string) $row['expires_at']];
    }

    public function delete(int $id): void
    {
        $this->db->execute('DELETE FROM password_tokens WHERE id = ?', [$id]);
    }

    /** Removes the user's link, if any: a new initial password replaces it. */
    public function deleteForUser(int $userId): int
    {
        return $this->db->execute('DELETE FROM password_tokens WHERE user_id = ?', [$userId]);
    }

    public function countForUser(int $userId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM password_tokens WHERE user_id = ?', [$userId]);
    }

    /** Removes expired links; used links are already gone. Called by the hourly prune job. */
    public function deleteExpired(\DateTimeImmutable $now): int
    {
        return $this->db->execute('DELETE FROM password_tokens WHERE expires_at <= ?', [$this->db->format($now)]);
    }
}
