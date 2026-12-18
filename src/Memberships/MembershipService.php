<?php

declare(strict_types=1);

namespace Mailkern\Memberships;

use Mailkern\Audit\AuditLog;
use Mailkern\Auth\InitialPassword;
use Mailkern\Db\Connection;
use Mailkern\Db\ListQuery;
use Mailkern\Db\Page;
use Mailkern\Deletion\ConfirmTokens;
use Mailkern\Deletion\DeletionPlan;
use Mailkern\Deletion\NotDeleted;
use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Role;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;
use Mailkern\Users\PasswordTokenRepository;
use Mailkern\Users\UserRepository;

/**
 * Memberships of a tenant, managed by operators, by members whose role carries the members scopes,
 * and by the tenant's API keys holding them. Rules (docs/PLAN.md sections 5 and 9):
 *
 * - nobody grants a role whose scopes they do not hold in the tenant, nor changes or removes a
 *   membership whose role they could not grant: only a full owner makes or removes owners;
 * - the last active owner of a tenant can be neither removed nor demoted (LastOwnerRule, also for deleting the
 *   person's account);
 * - one live membership per tenant and person; restoring is refused while another one is live, while
 *   the tenant or the person is deleted;
 * - adding an unknown e-mail address creates the account (see add()); removing the membership later
 *   leaves that account, which an operator deletes on the Users page;
 * - a membership has no children: hard delete erases the row and nothing else.
 */
final class MembershipService
{
    public function __construct(
        private readonly Connection $db,
        private readonly MembershipRepository $memberships,
        private readonly TenantRepository $tenants,
        private readonly UserRepository $users,
        private readonly AuditLog $audit,
        private readonly ConfirmTokens $tokens,
        private readonly PasswordTokenRepository $passwordTokens,
    ) {
    }

    /** @param array<string, mixed> $input */
    public function create(Actor $actor, string $tenantPublicId, array $input): Membership
    {
        return $this->add($actor, $tenantPublicId, $input)->membership;
    }

    /**
     * Adds a person by e-mail address (docs/PLAN.md, R2a):
     *
     * - a live account with that address is attached as it is: the caller learns nothing about it and
     *   gets no password;
     * - for an unknown address the account is created (never an operator) with a generated initial
     *   password and must_change_password, together with the membership, in one transaction; `name` is
     *   required then. The password is returned once, in the answer only. Both are audited, without the
     *   password. If any step fails, nothing is kept.
     *
     * @param array<string, mixed> $input
     */
    public function add(Actor $actor, string $tenantPublicId, array $input): MemberAdded
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MEMBERS_WRITE);
        $clean = MembershipRules::forCreate($input);
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore it before adding members.');
        }
        $this->requireGrantable($actor, $clean['role'], $tenant->id);
        return $this->db->transaction(function () use ($actor, $tenant, $clean): MemberAdded {
            $user = $this->users->liveByEmail($clean['email']);
            $password = null;
            if ($user === null) {
                if (!isset($clean['name'])) {
                    throw Failure::field('/name', 'required', 'Enter the person\'s name: there is no account with this e-mail address yet, so one is created.');
                }
                $password = InitialPassword::generate();
                $user = $this->users->create([
                    'email' => $clean['email'],
                    'name' => $clean['name'],
                    'password_hash' => InitialPassword::hash($password),
                    'must_change_password' => 1,
                    'is_operator' => 0,
                    'theme' => 'system',
                ], $actor);
                $this->audit->record($actor, $tenant->id, 'user.created', 'user', $user->publicId, ['email' => $user->email, 'is_operator' => false, 'via' => 'membership', 'initial_password_issued' => true]);
            } elseif ($this->memberships->liveTaken($tenant->id, $user->id)) {
                throw Failure::field('/email', 'taken', 'This person is already a member of the tenant.');
            }
            $membership = $this->memberships->create(['user_id' => $user->id, 'role' => $clean['role']], $actor, $tenant->id);
            $this->audit->record($actor, $tenant->id, 'membership.created', 'membership', $membership->publicId, ['user' => $user->publicId, 'role' => $clean['role']]);
            return new MemberAdded($membership, $password);
        });
    }

    /**
     * A new initial password for a member who has not chosen their own yet, replacing the earlier initial
     * password (and an unused set-password link from before initial passwords), which stop working.
     * Refused (409 account_in_use) when the person has chosen a password, the account is an operator or
     * also belongs to another tenant, so nobody takes over an account that someone uses or that another
     * tenant invited.
     */
    public function newInitialPassword(Actor $actor, string $tenantPublicId, string $publicId): MemberAdded
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MEMBERS_WRITE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): MemberAdded {
            $membership = $this->locked($tenant, $publicId);
            if ($membership->isDeleted()) {
                throw Failure::conflict('deleted', 'This membership is deleted. Restore it first.');
            }
            $this->requireGrantable($actor, $membership->role, $tenant->id);
            $user = $this->users->lock($membership->userId);
            if ($user === null || $user->isDeleted() || $user->operator || !$user->awaitingOwnPassword() || $this->memberships->countInOtherTenants($user->id, $tenant->id) > 0) {
                throw Failure::conflict('account_in_use', 'A new initial password can only be made for an account that was created for this tenant and whose owner has not chosen a password yet. A platform operator can help with any other account.');
            }
            $password = InitialPassword::generate();
            $this->users->update($user->id, $user->version, ['password_hash' => InitialPassword::hash($password), 'must_change_password' => 1])
                || throw Failure::conflict('account_in_use', 'The account changed while the password was made. Try again.');
            $this->passwordTokens->deleteForUser($user->id);
            $this->audit->record($actor, $tenant->id, 'membership.initial_password_issued', 'membership', $membership->publicId, ['user' => $user->publicId]);
            $membership = $this->memberships->find($publicId, $tenant->id) ?? throw Failure::notFound('membership');
            return new MemberAdded($membership, $password);
        });
    }

    public function get(Actor $actor, string $tenantPublicId, string $publicId): Membership
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MEMBERS_READ);
        return $this->memberships->find($publicId, $tenant->id) ?? throw Failure::notFound('membership');
    }

    /** @return Page<Membership> */
    public function list(Actor $actor, string $tenantPublicId, ListQuery $query): Page
    {
        return $this->memberships->list($query, $this->tenant($actor, $tenantPublicId, Scope::MEMBERS_READ)->id);
    }

    /** @param array<string, mixed> $input */
    public function update(Actor $actor, string $tenantPublicId, string $publicId, ?int $version, array $input): Membership
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MEMBERS_WRITE);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag) so a concurrent change is not overwritten.');
        }
        $clean = MembershipRules::forUpdate($input);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId, $version, $clean): Membership {
            $lastOwner = new LastOwnerRule($this->memberships);
            $lastOwner->lockTenants($tenant->id);
            $membership = $this->locked($tenant, $publicId);
            if ($membership->isDeleted()) {
                throw Failure::conflict('deleted', 'This membership is deleted. Restore it before editing it.');
            }
            if ($membership->version !== $version) {
                throw Failure::preconditionFailed("The membership changed since version $version; it is at version {$membership->version}. Load it again.");
            }
            $this->requireGrantable($actor, $membership->role, $tenant->id);
            if (isset($clean['role'])) {
                $this->requireGrantable($actor, $clean['role'], $tenant->id);
                if ($clean['role'] !== Role::OWNER) {
                    $lastOwner->guardMembership($membership, $tenant->id);
                }
            }
            $this->memberships->update($membership->id, $version, $clean) || throw Failure::preconditionFailed('The membership changed while you saved. Load it again.');
            $this->audit->record($actor, $tenant->id, 'membership.updated', 'membership', $membership->publicId, ['fields' => array_keys($clean)] + (isset($clean['role']) ? ['role' => $clean['role']] : []));
            return $this->memberships->find($publicId, $tenant->id) ?? throw Failure::notFound('membership');
        });
    }

    public function delete(Actor $actor, string $tenantPublicId, string $publicId): Membership
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MEMBERS_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): Membership {
            $lastOwner = new LastOwnerRule($this->memberships);
            $lastOwner->lockTenants($tenant->id);
            $membership = $this->locked($tenant, $publicId);
            if ($membership->isDeleted()) {
                return $membership;
            }
            $this->requireGrantable($actor, $membership->role, $tenant->id);
            $lastOwner->guardMembership($membership, $tenant->id);
            $this->memberships->softDelete($membership->id, $actor);
            $this->audit->record($actor, $tenant->id, 'membership.deleted', 'membership', $membership->publicId, ['user' => $membership->userPublicId]);
            return $this->memberships->find($publicId, $tenant->id) ?? throw Failure::notFound('membership');
        });
    }

    public function restore(Actor $actor, string $tenantPublicId, string $publicId): Membership
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MEMBERS_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): Membership {
            $membership = $this->locked($tenant, $publicId);
            if (!$membership->isDeleted()) {
                throw Failure::conflict('not_deleted', 'This membership is not deleted.');
            }
            if ($tenant->isInactive()) {
                throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore the tenant first.');
            }
            if (!$membership->userActive) {
                throw Failure::conflict('parent_deleted', 'The person is deleted. An operator restores the user first.');
            }
            $this->requireGrantable($actor, $membership->role, $tenant->id);
            if ($this->memberships->liveTaken($tenant->id, $membership->userId, $membership->id)) {
                throw Failure::conflict('restore_conflict', 'This person has another live membership of the tenant. Change that one instead.');
            }
            $this->memberships->restore($membership->id);
            $this->audit->record($actor, $tenant->id, 'membership.restored', 'membership', $membership->publicId, ['user' => $membership->userPublicId]);
            return $this->memberships->find($publicId, $tenant->id) ?? throw Failure::notFound('membership');
        });
    }

    /** @return array<string, mixed> */
    public function previewHardDelete(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MEMBERS_DELETE);
        $membership = $this->memberships->find($publicId, $tenant->id) ?? throw Failure::notFound('membership');
        NotDeleted::refuse($membership->isDeleted(), 'membership');
        $this->requireGrantable($actor, $membership->role, $tenant->id);
        $plan = $this->plan($membership);
        return $plan->toApi() + $this->tokens->issue($actor, $plan);
    }

    public function hardDelete(Actor $actor, string $tenantPublicId, string $publicId, ?string $token): void
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MEMBERS_DELETE);
        $this->db->transaction(function () use ($actor, $tenant, $publicId, $token): void {
            $membership = $this->locked($tenant, $publicId);
            NotDeleted::refuse($membership->isDeleted(), 'membership');
            $this->requireGrantable($actor, $membership->role, $tenant->id);
            $plan = $this->plan($membership);
            $this->tokens->consume($token, $actor, $plan);
            $this->memberships->hardDelete($membership->id);
            $this->audit->record($actor, $tenant->id, 'membership.erased', 'membership', $membership->publicId, ['user' => $membership->userPublicId, 'role' => $membership->role] + $plan->toApi());
        });
    }

    /** A membership has no children and records nothing as an actor: erasing it removes the row alone. */
    public function plan(Membership $membership): DeletionPlan
    {
        return new DeletionPlan('membership', $membership->publicId, $membership->email);
    }

    /** The tenant in the path, if the actor reaches it (404 otherwise), and the scope there (403). */
    private function tenant(Actor $actor, string $tenantPublicId, string $scope): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        return $tenant;
    }

    private function locked(Tenant $tenant, string $publicId): Membership
    {
        $found = $this->memberships->find($publicId, $tenant->id) ?? throw Failure::notFound('membership');
        return $this->memberships->lock($found->id) ?? throw Failure::notFound('membership');
    }

    private function requireGrantable(Actor $actor, string $role, int $tenantId): void
    {
        if (!$actor->holdsRole($role, $tenantId)) {
            throw Failure::forbidden('role_escalation', 'You can only grant, change or remove a role whose rights you hold yourself in this tenant. Only an owner manages owners.');
        }
    }
}
