<?php

declare(strict_types=1);

namespace Mailkern\Users;

use Mailkern\Db\ResourceRepository;

/** @extends ResourceRepository<User> */
final class UserRepository extends ResourceRepository
{
    public const string PREFIX = 'usr';

    protected function table(): string
    {
        return 'users';
    }

    protected function prefix(): string
    {
        return self::PREFIX;
    }

    protected function tenantScoped(): bool
    {
        return false;
    }

    protected function searchColumns(): array
    {
        return ['email', 'name', 'public_id'];
    }

    protected function hydrate(array $row): object
    {
        return User::fromRow($row);
    }

    public function byId(int $id): ?User
    {
        $row = $this->db->row('SELECT * FROM users WHERE id = ?', [$id]);
        return $row === null ? null : User::fromRow($row);
    }

    /** A live user by e-mail (soft-deleted users cannot sign in). */
    public function liveByEmail(string $email): ?User
    {
        $row = $this->db->row('SELECT * FROM users WHERE live_email = ?', [$email]);
        return $row === null ? null : User::fromRow($row);
    }

    public function liveEmailTaken(string $email, ?int $exceptId = null): bool
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM users WHERE live_email = ? AND id <> ?', [$email, $exceptId ?? 0]) > 0;
    }

    /** Active operators other than $exceptId, locked so two concurrent removals cannot both pass. */
    public function otherActiveOperators(int $exceptId): int
    {
        return count($this->db->rows('SELECT id FROM users WHERE is_operator = 1 AND deleted_at IS NULL AND id <> ? FOR UPDATE', [$exceptId]));
    }

    public function anyOperatorExists(): bool
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM users WHERE is_operator = 1 AND deleted_at IS NULL') > 0;
    }

    public function recordSignIn(int $id): void
    {
        $this->db->execute('UPDATE users SET last_sign_in_at = ? WHERE id = ?', [$this->db->now(), $id]);
    }
}
