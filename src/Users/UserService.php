<?php

declare(strict_types=1);

namespace Mailkern\Users;

use Mailkern\Audit\AuditLog;
use Mailkern\Auth\InitialPassword;
use Mailkern\Auth\ViewAs;
use Mailkern\Db\Connection;
use Mailkern\Db\ListQuery;
use Mailkern\Db\Page;
use Mailkern\Deletion\ActorReferences;
use Mailkern\Deletion\ConfirmTokens;
use Mailkern\Deletion\DeletionPlan;
use Mailkern\Deletion\NotDeleted;
use Mailkern\Kernel\Failure;
use Mailkern\Memberships\LastOwnerRule;
use Mailkern\Memberships\MembershipRepository;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;

/**
 * Users, managed by platform operators, and each person's own profile and sessions. Delete rules
 * (docs/PLAN.md section 5): soft delete revokes every session at once (restore does not bring them
 * back) and is blocked for the last active operator; hard delete cascades the sessions and detaches
 * the user from audit events and from records it created or deleted.
 */
final class UserService
{
    public function __construct(
        private readonly Connection $db,
        private readonly UserRepository $users,
        private readonly SessionRepository $sessions,
        private readonly AuditLog $audit,
        private readonly ConfirmTokens $tokens,
        private readonly ActorReferences $references,
        private readonly MembershipRepository $memberships,
        private readonly PasswordTokenRepository $passwordTokens,
        private readonly ?ViewAsRepository $viewAsRows = null,
        private readonly ?ViewAs $viewAs = null,
    ) {
    }

    public static function hash(string $password): string
    {
        return password_hash($password, PASSWORD_ARGON2ID);
    }

    /** @param array<string, mixed> $input */
    public function create(Actor $actor, array $input): User
    {
        return $this->createAccount($actor, $input)->user;
    }

    /**
     * A new user (work item #334). With no password in the input, Mailkern makes an initial password and
     * returns it, once, for the operator to hand over. A person must replace a password someone else chose
     * at first sign-in: an initial password, and a password an operator typed in. Only the server itself
     * (Actor::system, as the browser seed and the tests use it) sets a password that is final.
     *
     * @param array<string, mixed> $input
     */
    public function createAccount(Actor $actor, array $input): UserCreated
    {
        Access::requireOperator($actor);
        $clean = UserRules::forCreate($input);
        $initial = isset($clean['password']) ? null : InitialPassword::generate();
        $mustChange = $initial !== null || $actor->type !== Actor::SYSTEM;
        return $this->db->transaction(function () use ($actor, $clean, $initial, $mustChange): UserCreated {
            if ($this->users->liveEmailTaken($clean['email'])) {
                throw Failure::field('/email', 'taken', 'Another user already has this e-mail address.');
            }
            $user = $this->users->create([
                'email' => $clean['email'],
                'name' => $clean['name'],
                'password_hash' => self::hash($initial ?? (string) $clean['password']),
                'must_change_password' => (int) $mustChange,
                'is_operator' => (int) ($clean['is_operator'] ?? false),
                'theme' => $clean['theme'] ?? 'system',
            ], $actor);
            $this->audit->record($actor, null, 'user.created', 'user', $user->publicId, ['email' => $user->email, 'is_operator' => $user->operator, 'initial_password_issued' => $initial !== null]);
            return new UserCreated($user, $initial);
        });
    }

    /**
     * A new initial password for a user who has not been handed theirs yet or lost it (work item #334):
     * shown once, it replaces the password, signs every session of the user out, ends any view-as of the
     * user and must be replaced at the next sign-in. Not for the operator's own account: that is changed on
     * the profile, with the current password.
     */
    public function newInitialPassword(Actor $actor, string $publicId): UserCreated
    {
        Access::requireOperator($actor);
        $initial = InitialPassword::generate();
        $user = $this->db->transaction(function () use ($actor, $publicId, $initial): User {
            $user = $this->get($actor, $publicId);
            if ($user->isDeleted()) {
                throw Failure::conflict('deleted', 'This user is deleted. Restore it first.');
            }
            if ($user->id === $actor->userId()) {
                throw Failure::conflict('own_account', 'This is your own account: change your password on your profile.');
            }
            $this->users->update($user->id, $user->version, ['password_hash' => self::hash($initial), 'must_change_password' => 1])
                || throw Failure::preconditionFailed('The user changed while you saved. Load it again.');
            $this->sessions->deleteAllForUser($user->id);
            $this->audit->record($actor, null, 'user.initial_password_issued', 'user', $user->publicId, ['email' => $user->email]);
            return $this->get($actor, $publicId);
        });
        $this->viewAs?->endForTarget($user->id, 'ended');
        return new UserCreated($user, $initial);
    }

    public function get(Actor $actor, string $publicId): User
    {
        Access::requireOperator($actor);
        return $this->users->find($publicId) ?? throw Failure::notFound('user');
    }

    /** @return Page<User> */
    public function list(Actor $actor, ListQuery $query): Page
    {
        Access::requireOperator($actor);
        return $this->users->list($query);
    }

    /** @param array<string, mixed> $input */
    public function update(Actor $actor, string $publicId, ?int $version, array $input): User
    {
        Access::requireOperator($actor);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag) so a concurrent change is not overwritten.');
        }
        $updated = $this->db->transaction(function () use ($actor, $publicId, $version, $input): User {
            $user = $this->get($actor, $publicId);
            $clean = UserRules::forUpdate($input, $user);
            $this->guardEditable($user, $version);
            if (isset($clean['email']) && $this->users->liveEmailTaken($clean['email'], $user->id)) {
                throw Failure::field('/email', 'taken', 'Another user already has this e-mail address.');
            }
            if (($clean['is_operator'] ?? true) === false && $user->operator && $this->users->otherActiveOperators($user->id) === 0) {
                throw Failure::conflict('last_operator', 'This is the last active operator. Make someone else an operator first.');
            }
            // A password an operator sets for someone else is theirs to replace at the next sign-in (#334).
            $columns = $this->columns($clean) + (isset($clean['password']) && $user->id !== $actor->userId() ? ['must_change_password' => 1] : []);
            $this->users->update($user->id, $version, $columns) || throw Failure::preconditionFailed('The user changed while you saved. Load it again.');
            if (isset($clean['password'])) {
                $this->sessions->deleteAllForUser($user->id);
            }
            $this->audit->record($actor, null, 'user.updated', 'user', $user->publicId, ['fields' => array_keys($clean)]);
            return $user;
        });
        if (isset($input['password']) || isset($input['is_operator'])) {
            $this->viewAs?->endForTarget($updated->id, 'ended');
        }
        return $this->get($actor, $publicId);
    }

    public function delete(Actor $actor, string $publicId): User
    {
        Access::requireOperator($actor);
        $user = $this->db->transaction(function () use ($actor, $publicId): User {
            $user = $this->get($actor, $publicId);
            if ($user->isDeleted()) {
                return $user;
            }
            if ($user->operator && $this->users->otherActiveOperators($user->id) === 0) {
                throw Failure::conflict('last_operator', 'This is the last active operator and cannot be deleted. Make someone else an operator first.');
            }
            // A tenant never loses its last owner (work item #707), not by deleting the owner's account either.
            (new LastOwnerRule($this->memberships))->guardUser($user->id);
            $this->users->softDelete($user->id, $actor);
            $revoked = $this->sessions->deleteAllForUser($user->id);
            $this->audit->record($actor, null, 'user.deleted', 'user', $user->publicId, ['sessions_revoked' => $revoked]);
            return $this->get($actor, $publicId);
        });
        $this->viewAs?->endForTarget($user->id, 'ended');
        return $user;
    }

    public function restore(Actor $actor, string $publicId): User
    {
        Access::requireOperator($actor);
        return $this->db->transaction(function () use ($actor, $publicId): User {
            $user = $this->get($actor, $publicId);
            if (!$user->isDeleted()) {
                throw Failure::conflict('not_deleted', 'This user is not deleted.');
            }
            if ($this->users->liveEmailTaken($user->email, $user->id)) {
                throw Failure::conflict('restore_conflict', 'Another active user has this e-mail address now. Change or delete that user first.');
            }
            $this->users->restore($user->id);
            $this->audit->record($actor, null, 'user.restored', 'user', $user->publicId);
            return $this->get($actor, $publicId);
        });
    }

    /** @return array<string, mixed> */
    public function previewHardDelete(Actor $actor, string $publicId): array
    {
        $user = $this->get($actor, $publicId);
        NotDeleted::refuse($user->isDeleted(), 'user');
        $plan = $this->plan($user);
        return $plan->toApi() + $this->tokens->issue($actor, $plan);
    }

    public function hardDelete(Actor $actor, string $publicId, ?string $token): void
    {
        Access::requireOperator($actor);
        $this->db->transaction(function () use ($actor, $publicId, $token): void {
            $user = $this->users->lock($this->get($actor, $publicId)->id) ?? throw Failure::notFound('user');
            NotDeleted::refuse($user->isDeleted(), 'user');
            $plan = $this->plan($user);
            $this->tokens->consume($token, $actor, $plan);
            $this->references->detach(Actor::USER, $user->id);
            $this->users->hardDelete($user->id);
            $this->audit->record($actor, null, 'user.erased', 'user', $user->publicId, ['email' => $user->email] + $plan->toApi());
        });
    }

    public function plan(User $user): DeletionPlan
    {
        $plan = (new DeletionPlan('user', $user->publicId, $user->email))
            ->cascade('session', $this->sessions->countForUser($user->id), 'Sessions of this user')
            ->cascade('membership', $this->memberships->countForUser($user->id), 'Memberships of this user in tenants, removed ones included')
            ->cascade('set_password_link', $this->passwordTokens->countForUser($user->id), 'An unused set-password link of this user')
            ->cascade('view_as', $this->viewAsRows?->countForUser($user->id) ?? 0, 'Records of an operator viewing as this user, or of this operator viewing as others (the audit events stay)')
            // The foreign key takes it with the user row (work item #737).
            ->cascade('profile_picture', (new UserPictureRepository($this->db))->countForUser($user->id), 'The profile picture of this user');
        $this->references->addTo($plan, Actor::USER, $user->id);
        return $plan;
    }

    // --- A person's own profile and sessions -------------------------------------------------------

    public function me(Actor $actor): User
    {
        $id = Access::requireUser($actor);
        return $this->users->byId($id) ?? throw Failure::unauthenticated('Your account no longer exists.');
    }

    /** @param array<string, mixed> $input */
    public function updateProfile(Actor $actor, array $input, ?int $currentSessionId = null): User
    {
        $user = $this->me($actor);
        $clean = UserRules::forProfile($input, $user);
        unset($clean['current_password']);
        return $this->db->transaction(function () use ($actor, $user, $clean, $currentSessionId): User {
            $columns = $this->columns($clean) + (isset($clean['password']) ? ['must_change_password' => 0] : []);
            $this->users->update($user->id, $user->version, $columns) || throw Failure::preconditionFailed('Your profile changed while you saved. Load it again.');
            if (isset($clean['password'])) {
                foreach ($this->sessions->listForUser($user->id) as $session) {
                    if ($session->id !== $currentSessionId) {
                        $this->sessions->delete($session->id);
                    }
                }
            }
            $this->audit->record($actor, null, 'user.profile_updated', 'user', $user->publicId, ['fields' => array_keys($clean)]);
            return $this->me($actor);
        });
    }

    /**
     * The first password a person chooses after signing in with the initial password "Add member" gave
     * them (docs/PLAN.md, R2a). Only while must_change_password is set (409 not_required otherwise); the
     * usual password rules, and not the initial password itself. Clears the flag, so the initial password
     * is dead, and signs the account's other sessions out, as a password change does.
     *
     * @param array<string, mixed> $input ['password' => …]
     */
    public function choosePassword(Actor $actor, array $input, ?int $currentSessionId = null): User
    {
        $user = $this->me($actor);
        if (!$user->mustChangePassword) {
            throw Failure::conflict('not_required', 'Your password is your own already. Change it on your profile, with your current password.');
        }
        $clean = UserRules::forChosenPassword($input, $user);
        return $this->db->transaction(function () use ($actor, $user, $clean, $currentSessionId): User {
            $this->users->update($user->id, $user->version, ['password_hash' => self::hash($clean['password']), 'must_change_password' => 0])
                || throw Failure::conflict('not_required', 'Your account changed while you saved. Sign in again.');
            foreach ($this->sessions->listForUser($user->id) as $session) {
                if ($session->id !== $currentSessionId) {
                    $this->sessions->delete($session->id);
                }
            }
            $this->audit->record($actor, null, 'user.password_set', 'user', $user->publicId, ['via' => 'initial_password']);
            return $this->me($actor);
        });
    }

    /** @return list<Session> */
    public function sessions(Actor $actor, ?string $userPublicId = null): array
    {
        return $this->sessions->listForUser($this->sessionOwner($actor, $userPublicId)->id);
    }

    public function revokeSession(Actor $actor, string $sessionPublicId, ?string $userPublicId = null): void
    {
        $owner = $this->sessionOwner($actor, $userPublicId);
        $session = $this->sessions->forUser($owner->id, $sessionPublicId) ?? throw Failure::notFound('session');
        $this->db->transaction(function () use ($actor, $owner, $session): void {
            $this->sessions->delete($session->id);
            $this->audit->record($actor, null, 'session.revoked', 'session', $session->publicId, ['user' => $owner->publicId]);
        });
    }

    /** Your own sessions, or, for an operator, anyone's. */
    private function sessionOwner(Actor $actor, ?string $userPublicId): User
    {
        if ($userPublicId === null) {
            return $this->me($actor);
        }
        return $this->get($actor, $userPublicId);
    }

    private function guardEditable(User $user, int $version): void
    {
        if ($user->isDeleted()) {
            throw Failure::conflict('deleted', 'This user is deleted. Restore it before editing it.');
        }
        if ($user->version !== $version) {
            throw Failure::preconditionFailed("The user changed since version $version; it is at version {$user->version}. Load it again.");
        }
    }

    /**
     * @param array<string, mixed> $clean
     * @return array<string, mixed>
     */
    private function columns(array $clean): array
    {
        $columns = [];
        foreach (['email', 'name', 'theme'] as $name) {
            if (array_key_exists($name, $clean)) {
                $columns[$name] = $clean[$name];
            }
        }
        if (array_key_exists('is_operator', $clean)) {
            $columns['is_operator'] = (int) $clean['is_operator'];
        }
        if (isset($clean['password'])) {
            $columns['password_hash'] = self::hash((string) $clean['password']);
        }
        return $columns;
    }
}
