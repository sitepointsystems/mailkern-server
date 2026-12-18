<?php

declare(strict_types=1);

namespace Mailkern\Auth;

use Mailkern\Audit\AuditLog;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\RedisProvider;
use Mailkern\Kernel\Secrets;
use Mailkern\Memberships\MembershipRepository;
use Mailkern\Tenancy\Actor;
use Mailkern\Users\Session;
use Mailkern\Users\SessionRepository;
use Mailkern\Users\User;
use Mailkern\Users\UserRepository;
use Mailkern\Users\ViewAsRepository;

/**
 * Sign-in for the admin UI. A session token is 32 random bytes in an HttpOnly cookie; the database
 * keeps only its HMAC. Each form and each cookie-authenticated API call carries a CSRF token derived
 * from the session token. Failed sign-ins are limited per e-mail address and per IP address.
 */
final class SessionAuth
{
    public const string COOKIE = 'mk_session';
    public const int LIFETIME_DAYS = 7;
    public const int MAX_FAILURES = 10;
    public const int FAILURE_WINDOW_SECONDS = 900;

    public function __construct(
        private readonly UserRepository $users,
        private readonly SessionRepository $sessions,
        private readonly AuditLog $audit,
        private readonly Secrets $secrets,
        private readonly RedisProvider $redis,
        private readonly Clock $clock,
        private readonly MembershipRepository $memberships,
        private readonly ViewAsRepository $viewAs,
    ) {
    }

    /**
     * The actor for a signed-in person, built per request: their live memberships of live tenants
     * decide which tenants they reach and with which role, so a removed membership or a deleted tenant
     * takes effect on the next request. $viewAs: the operator viewing as the user (work item #334), from
     * resolve(); the actor then reaches what the user reaches and is recorded as "operator as user".
     *
     * @param array{id: string, operator_id: int, operator_public_id: string, operator_email: string, expires_at: string}|null $viewAs
     */
    public function actorFor(User $user, ?string $ip = null, ?array $viewAs = null): Actor
    {
        return Actor::user($user->id, $user->publicId, $user->email, $user->operator, $ip, $user->operator ? [] : $this->memberships->reachableTenantsOfUser($user->id), $viewAs);
    }

    /** @return array{token: string, session: Session, user: User} */
    public function signIn(string $email, string $password, string $ip, string $userAgent): array
    {
        $email = strtolower(trim($email));
        $keys = ['mk:signin:email:' . hash('sha256', $email), 'mk:signin:ip:' . hash('sha256', $ip)];
        foreach ($keys as $key) {
            if ((int) $this->redis->get()->get($key) >= self::MAX_FAILURES) {
                throw Failure::tooManyRequests('Too many failed sign-ins. Wait 15 minutes and try again.');
            }
        }
        $user = $this->users->liveByEmail($email);
        // Verify against a fixed hash when the user does not exist, so timing does not tell.
        static $unknownUserHash = null;
        $unknownUserHash ??= password_hash(bin2hex(random_bytes(16)), PASSWORD_ARGON2ID);
        $hash = $user?->passwordHash ?? $unknownUserHash;
        if (!password_verify($password, $hash) || $user === null) {
            foreach ($keys as $key) {
                $this->redis->get()->incr($key);
                $this->redis->get()->expire($key, self::FAILURE_WINDOW_SECONDS);
            }
            throw Failure::field('/password', 'invalid_credentials', 'The e-mail address or the password is not right.');
        }
        $this->redis->get()->del($keys);
        if (password_needs_rehash($user->passwordHash, PASSWORD_ARGON2ID)) {
            $this->users->update($user->id, $user->version, ['password_hash' => password_hash($password, PASSWORD_ARGON2ID)]);
        }
        return $this->startSession($user, $ip, $userAgent);
    }

    /**
     * A new session for a person who just proved who they are: by their password, or by setting their
     * first password through a set-password link.
     *
     * @return array{token: string, session: Session, user: User}
     */
    public function startSession(User $user, string $ip, string $userAgent): array
    {
        $token = rtrim(strtr(base64_encode(random_bytes(32)), '+/', '-_'), '=');
        $session = $this->sessions->create($user->id, $this->hashToken($token), $ip, $userAgent, $this->clock->now()->modify('+' . self::LIFETIME_DAYS . ' days'));
        $this->users->recordSignIn($user->id);
        $actor = $this->actorFor($user, $ip);
        $this->audit->record($actor, null, 'user.signed_in', 'session', $session->publicId);
        return ['token' => $token, 'session' => $session, 'user' => $user];
    }

    /**
     * The live session behind a cookie value. A session of a view-as (work item #334) lives only while its
     * view-as has not ended, and never for an operator account.
     *
     * @return array{session: Session, user: User, view_as: array{id: string, operator_id: int, operator_public_id: string, operator_email: string, expires_at: string}|null}|null
     */
    public function resolve(string $token): ?array
    {
        if ($token === '' || strlen($token) > 64) {
            return null;
        }
        $session = $this->sessions->liveByTokenHash($this->hashToken($token));
        if ($session === null) {
            return null;
        }
        $user = $this->users->byId($session->userId);
        if ($user === null || $user->isDeleted()) {
            return null;
        }
        $viewAs = null;
        if ($session->viewAsId !== null) {
            $viewAs = $this->viewAs->info($session->viewAsId);
            if ($viewAs === null || $user->operator) {
                return null;
            }
        }
        $this->sessions->touch($session->id);
        return ['session' => $session, 'user' => $user, 'view_as' => $viewAs];
    }

    public function signOut(string $token): void
    {
        $session = $this->sessions->liveByTokenHash($this->hashToken($token));
        if ($session !== null) {
            $this->sessions->delete($session->id);
        }
    }

    public function csrfToken(string $sessionToken): string
    {
        return $this->secrets->mac('csrf', $sessionToken);
    }

    public function csrfValid(string $sessionToken, ?string $presented): bool
    {
        return $presented !== null && $presented !== '' && hash_equals($this->csrfToken($sessionToken), $presented);
    }

    public function hashToken(string $token): string
    {
        return $this->secrets->mac('session', $token);
    }
}
