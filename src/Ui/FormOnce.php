<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Kernel\RedisProvider;

/**
 * One-time form tokens (work item #707, QA report 1): every admin UI form carries a random `_once` value
 * (View's form_once()), and the first POST that carries it spends it, per session. A repeat of the same
 * POST (a double click, a second submit, Back and submit again) does not act a second time: it gets the
 * first one's result (the page it led to) with a calm "already done" message.
 *
 * Kept in Redis for a day: the first POST claims the token ("pending"), and its outcome replaces that once
 * it has answered. An answer that did nothing (a refusal or a form with errors, status 400 and up) frees
 * the token again, so the form can be corrected and sent.
 */
final class FormOnce
{
    public const string FIELD = '_once';
    private const int TTL = 86400;
    private const string PENDING = 'pending';

    public function __construct(private readonly RedisProvider $redis)
    {
    }

    public static function newToken(): string
    {
        return bin2hex(random_bytes(16));
    }

    public static function valid(string $token): bool
    {
        return preg_match('/^[0-9a-f]{32}$/', $token) === 1;
    }

    /**
     * Claims the token for this session. Null when this POST is the first; otherwise what the first left:
     * a location it redirected to, '' when it answered without one, or "pending" while it is still running.
     */
    public function claim(int $sessionId, string $token): ?string
    {
        $key = self::key($sessionId, $token);
        $redis = $this->redis->get();
        if ($redis->set($key, self::PENDING, ['nx', 'ex' => self::TTL]) === true) {
            return null;
        }
        $seen = $redis->get($key);
        return is_string($seen) ? $seen : '';
    }

    /**
     * What an earlier POST with the token left, waiting up to $waitMs while it is still running (the
     * second click of a double click arrives while the first is being done).
     */
    public function await(int $sessionId, string $token, int $waitMs = 3000): string
    {
        $key = self::key($sessionId, $token);
        $redis = $this->redis->get();
        for ($waited = 0; ; $waited += 100) {
            $seen = $redis->get($key);
            $seen = is_string($seen) ? $seen : '';
            if ($seen !== self::PENDING || $waited >= $waitMs) {
                return $seen;
            }
            usleep(100_000);
        }
    }

    /** Records the first POST's outcome: the location it redirected to, or '' for an answer in place. */
    public function done(int $sessionId, string $token, string $location): void
    {
        $this->redis->get()->set(self::key($sessionId, $token), 'done:' . $location, ['ex' => self::TTL]);
    }

    /** The first POST did nothing (it was refused or its form had errors): the token may be sent again. */
    public function release(int $sessionId, string $token): void
    {
        $this->redis->get()->del(self::key($sessionId, $token));
    }

    public static function isPending(string $seen): bool
    {
        return $seen === self::PENDING;
    }

    /** The location the first POST redirected to, or null when it answered in place. */
    public static function location(string $seen): ?string
    {
        if (!str_starts_with($seen, 'done:') || strlen($seen) <= 5) {
            return null;
        }
        return substr($seen, 5);
    }

    private static function key(int $sessionId, string $token): string
    {
        return 'mk:once:' . $sessionId . ':' . $token;
    }
}
