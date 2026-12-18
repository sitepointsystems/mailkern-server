<?php

declare(strict_types=1);

namespace Mailkern\Auth;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\RedisProvider;
use Mailkern\Kernel\Secrets;
use Mailkern\Tenancy\Actor;
use Mailkern\Users\PasswordTokenRepository;
use Mailkern\Users\User;
use Mailkern\Users\UserRepository;
use Mailkern\Users\UserRules;

/**
 * One-time set-password links, which "Add member" gave new accounts from PR 10 until initial passwords
 * replaced them (docs/PLAN.md, R2a and decision 13). Mailkern no longer issues links: this class keeps the
 * links already handed out working until they are used, replaced by a new initial password or expire
 * (72 hours). Once no unused link can exist, it goes with the public page and the password_tokens table.
 * issue() stays only so the tests can make such a link.
 *
 * - The token is 32 random bytes; the database keeps only its HMAC, with a key derived from APP_KEY.
 * - It is valid for 72 hours and works once. A new link for the same account replaces the earlier one.
 * - It only works while the account is live, is not an operator and has no password yet.
 * - An unknown, expired, used or replaced token gets one neutral answer, and failed lookups are limited
 *   per IP address like failed sign-ins.
 * - No e-mail is sent: whoever added the person passes the link on.
 */
final class SetPasswordLinks
{
    public const int TTL_HOURS = 72;
    public const string PATH = '/set-password/';
    public const string INVALID = 'This link does not work. It may have expired, been used already or been replaced by a newer one. Ask the person who added you for a new link.';

    public function __construct(
        private readonly Connection $db,
        private readonly PasswordTokenRepository $tokens,
        private readonly UserRepository $users,
        private readonly SessionAuth $sessions,
        private readonly AuditLog $audit,
        private readonly Secrets $secrets,
        private readonly RedisProvider $redis,
        private readonly Clock $clock,
    ) {
    }

    /**
     * A new link for the account, replacing any earlier one. Call inside the transaction that decides
     * the account may have one. The token leaves Mailkern only in this return value.
     *
     * @return array{path: string, expires_at: string}
     */
    public function issue(User $user): array
    {
        $token = rtrim(strtr(base64_encode(random_bytes(32)), '+/', '-_'), '=');
        $expires = $this->clock->now()->modify('+' . self::TTL_HOURS . ' hours');
        $this->tokens->replace($user->id, $this->hash($token), $expires);
        return ['path' => self::PATH . $token, 'expires_at' => gmdate('Y-m-d\TH:i:s.000\Z', $expires->getTimestamp())];
    }

    /** The account a link may still set a password for, or null; a null counts as a failed attempt from $ip. */
    public function accountFor(string $token, string $ip): ?User
    {
        $this->guard($ip);
        $row = self::wellFormed($token) ? $this->tokens->byHash($this->hash($token)) : null;
        $user = $row === null ? null : $this->usable($row);
        if ($user === null) {
            $this->failed($ip);
        }
        return $user;
    }

    /**
     * Sets the account's first password and uses the link up, then signs the person in.
     *
     * @param array<string, mixed> $input ['password' => …]
     * @return array{token: string, user: User} the new session's token
     */
    public function complete(string $token, array $input, string $ip, string $userAgent): array
    {
        $this->guard($ip);
        $user = $this->db->transaction(function () use ($token, $input, $ip): ?User {
            $row = self::wellFormed($token) ? $this->tokens->lockByHash($this->hash($token)) : null;
            $user = $row === null ? null : $this->usable($row);
            if ($row === null || $user === null) {
                return null;
            }
            $clean = UserRules::forSetPassword($input, $user);
            $this->users->update($user->id, $user->version, ['password_hash' => password_hash($clean['password'], PASSWORD_ARGON2ID)])
                || throw Failure::conflict('link_invalid', self::INVALID);
            $this->tokens->delete($row['id']);
            $actor = Actor::user($user->id, $user->publicId, $user->email, false, $ip);
            $this->audit->record($actor, null, 'user.password_set', 'user', $user->publicId, ['via' => 'set_password_link']);
            return $this->users->byId($user->id);
        });
        if ($user === null) {
            $this->failed($ip);
            throw Failure::conflict('link_invalid', self::INVALID);
        }
        $session = $this->sessions->startSession($user, $ip, $userAgent);
        return ['token' => $session['token'], 'user' => $user];
    }

    /** @param array{id: int, user_id: int, expires_at: string} $row */
    private function usable(array $row): ?User
    {
        if ($row['expires_at'] <= $this->db->now()) {
            return null;
        }
        $user = $this->users->byId($row['user_id']);
        if ($user === null || $user->isDeleted() || $user->operator || $user->hasPassword()) {
            return null;
        }
        return $user;
    }

    private static function wellFormed(string $token): bool
    {
        return preg_match('/^[A-Za-z0-9_-]{43}$/', $token) === 1;
    }

    private function hash(string $token): string
    {
        return $this->secrets->mac('set-password', $token);
    }

    private function key(string $ip): string
    {
        return 'mk:setpw:ip:' . hash('sha256', $ip);
    }

    private function guard(string $ip): void
    {
        if ((int) $this->redis->get()->get($this->key($ip)) >= SessionAuth::MAX_FAILURES) {
            throw Failure::tooManyRequests('Too many links that did not work. Wait 15 minutes and try again.');
        }
    }

    private function failed(string $ip): void
    {
        $this->redis->get()->incr($this->key($ip));
        $this->redis->get()->expire($this->key($ip), SessionAuth::FAILURE_WINDOW_SECONDS);
    }
}
