<?php

declare(strict_types=1);

namespace Mailkern\Memberships;

use Mailkern\Db\ResourceRepository;
use Mailkern\Users\User;

/** @extends ResourceRepository<Membership> */
final class MembershipRepository extends ResourceRepository
{
    public const string PREFIX = 'mem';

    protected function table(): string
    {
        return 'memberships';
    }

    protected function prefix(): string
    {
        return self::PREFIX;
    }

    protected function tenantScoped(): bool
    {
        return true;
    }

    protected function searchColumns(): array
    {
        return ['user_email', 'user_name', 'role', 'public_id'];
    }

    protected function source(): string
    {
        // user_invited: the person has not chosen a password of their own yet (User::awaitingOwnPassword):
        // still on the initial password, or, from before initial passwords, no password and no sign-in.
        return '(SELECT m.*, u.public_id AS user_public_id, u.email AS user_email, u.name AS user_name, u.deleted_at AS user_deleted_at,'
            . " (u.must_change_password = 1 OR (u.password_hash LIKE '" . User::UNSET_PASSWORD . "%' AND u.last_sign_in_at IS NULL)) AS user_invited"
            . ' FROM memberships m JOIN users u ON u.id = m.user_id) AS src';
    }

    protected function hydrate(array $row): object
    {
        return Membership::fromRow($row);
    }

    /**
     * A user's live memberships of live tenants: what the person reaches.
     *
     * @return array<int, array{membership_id: string, public_id: string, name: string, role: string}> by tenant id
     */
    public function liveTenantsOfUser(int $userId): array
    {
        $rows = $this->db->rows(
            'SELECT m.public_id AS membership_id, m.role, t.id AS tenant_id, t.public_id, t.name, t.parent_tenant_id FROM memberships m'
            . ' JOIN tenants t ON t.id = m.tenant_id LEFT JOIN tenants tp ON tp.id = t.parent_tenant_id'
            . ' WHERE m.user_id = ? AND m.deleted_at IS NULL AND t.deleted_at IS NULL AND tp.deleted_at IS NULL ORDER BY t.name, t.id',
            [$userId],
        );
        $out = [];
        foreach ($rows as $row) {
            $out[(int) $row['tenant_id']] = ['membership_id' => (string) $row['membership_id'], 'public_id' => (string) $row['public_id'], 'name' => (string) $row['name'], 'role' => (string) $row['role'], 'is_child' => $row['parent_tenant_id'] !== null];
        }
        return $out;
    }

    /**
     * What a person reaches (slice 12): their live memberships, and the live children of each top-level tenant
     * they are a member of, with the role they hold in the parent. A child reached that way carries the parent's
     * public id in `via`; a membership in the child itself wins over the inherited role.
     *
     * @return array<int, array{membership_id: string, public_id: string, name: string, role: string, is_child: bool, via?: string}> by tenant id
     */
    public function reachableTenantsOfUser(int $userId): array
    {
        $out = $this->liveTenantsOfUser($userId);
        $parents = array_filter($out, static fn (array $t): bool => !$t['is_child']);
        if ($parents === []) {
            return $out;
        }
        $rows = $this->db->rows(
            'SELECT t.id, t.public_id, t.name, t.parent_tenant_id FROM tenants t WHERE t.deleted_at IS NULL AND t.parent_tenant_id IN ('
            . implode(', ', array_fill(0, count($parents), '?')) . ') ORDER BY t.name, t.id',
            array_keys($parents),
        );
        foreach ($rows as $row) {
            $parent = $parents[(int) $row['parent_tenant_id']];
            $out[(int) $row['id']] ??= ['membership_id' => '', 'public_id' => (string) $row['public_id'], 'name' => (string) $row['name'], 'role' => $parent['role'], 'is_child' => true, 'via' => $parent['public_id']];
        }
        return $out;
    }

    public function liveTaken(int $tenantId, int $userId, int $exceptId = 0): bool
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM memberships WHERE tenant_id = ? AND live_user_id = ? AND id <> ?', [$tenantId, $userId, $exceptId]) > 0;
    }

    /** Live owners of the tenant whose user is live, other than $exceptId; locked against a concurrent removal. */
    public function otherActiveOwners(int $tenantId, int $exceptId): int
    {
        return count($this->db->rows(
            "SELECT m.id FROM memberships m JOIN users u ON u.id = m.user_id WHERE m.tenant_id = ? AND m.role = 'owner'"
            . ' AND m.deleted_at IS NULL AND u.deleted_at IS NULL AND m.id <> ? FOR UPDATE',
            [$tenantId, $exceptId],
        ));
    }

    /**
     * Locks the tenants' rows, in id order: the owner lock of LastOwnerRule, taken before any membership or user row,
     * so changes to one tenant's owners run one after the other.
     *
     * @param list<int> $tenantIds
     */
    public function lockTenants(array $tenantIds): void
    {
        $tenantIds = array_values(array_unique($tenantIds));
        sort($tenantIds);
        foreach ($tenantIds as $tenantId) {
            $this->db->rows('SELECT id FROM tenants WHERE id = ? FOR UPDATE', [$tenantId]);
        }
    }

    /**
     * The user's live owner memberships, of tenants not erased: [tenant id => membership id].
     *
     * @return array<int, int>
     */
    public function liveOwnerMembershipsOfUser(int $userId): array
    {
        $out = [];
        foreach ($this->db->rows("SELECT id, tenant_id FROM memberships WHERE user_id = ? AND role = 'owner' AND deleted_at IS NULL ORDER BY tenant_id", [$userId]) as $row) {
            $out[(int) $row['tenant_id']] = (int) $row['id'];
        }
        return $out;
    }

    /** Memberships of the user in other tenants, removed ones included. */
    public function countInOtherTenants(int $userId, int $tenantId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM memberships WHERE user_id = ? AND tenant_id <> ?', [$userId, $tenantId]);
    }

    public function countForUser(int $userId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM memberships WHERE user_id = ?', [$userId]);
    }
}
