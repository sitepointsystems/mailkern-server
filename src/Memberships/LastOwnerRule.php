<?php

declare(strict_types=1);

namespace Mailkern\Memberships;

use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Role;

/**
 * The last-owner rule (work item #707, QA report 5), in one place: a tenant never loses its last active owner,
 * whether by removing the membership, changing its role, or deleting the person's account; every path gives the
 * same refusal. An active owner is a live owner membership of a live user.
 *
 * Every path runs inside the caller's transaction and locks the tenant's row first (lockTenants), before any
 * membership or user row, so two changes to the same tenant's owners run one after the other and always see each
 * other's result: two owners removing each other at once leave one, not none.
 */
final class LastOwnerRule
{
    public const string CODE = 'last_owner';
    public const string MESSAGE = 'This is the last owner of the tenant and cannot be removed. Make someone else an owner first.';

    public function __construct(private readonly MembershipRepository $memberships)
    {
    }

    /** Takes the tenants' owner lock, in id order. Call it first in the transaction. */
    public function lockTenants(int ...$tenantIds): void
    {
        $this->memberships->lockTenants($tenantIds);
    }

    /** Refuses when $membership is the tenant's last active owner and is about to stop being one. */
    public function guardMembership(Membership $membership, int $tenantId): void
    {
        if ($membership->role === Role::OWNER && !$membership->isDeleted() && $membership->userActive
            && $this->memberships->otherActiveOwners($tenantId, $membership->id) === 0) {
            throw self::refusal();
        }
    }

    /**
     * Before a person's account is deleted: refuses when they are the last active owner of any tenant they own.
     * Takes the lock of every such tenant itself.
     */
    public function guardUser(int $userId): void
    {
        $owned = $this->memberships->liveOwnerMembershipsOfUser($userId);
        $this->memberships->lockTenants(array_keys($owned));
        // Read again under the locks: a membership made owner in the meantime counts too.
        $owned = $this->memberships->liveOwnerMembershipsOfUser($userId);
        $this->memberships->lockTenants(array_keys($owned));
        foreach ($owned as $tenantId => $membershipId) {
            if ($this->memberships->otherActiveOwners($tenantId, $membershipId) === 0) {
                throw self::refusal();
            }
        }
    }

    public static function refusal(): Failure
    {
        return Failure::conflict(self::CODE, self::MESSAGE);
    }
}
