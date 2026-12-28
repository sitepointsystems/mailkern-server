<?php

declare(strict_types=1);

namespace Mailkern\Shared\RateLimit;

use Mailkern\Kernel\Clock;

/**
 * Sliding-window and token-bucket limits in Redis. Keys carry an opaque tenant namespace so one
 * tenant can never consume another's budget.
 *
 * Copied from HeySender (Shared/RateLimit/RateLimiter, commit 8e7b90f): the namespace and the key prefix,
 * and reset(), which missed the token bucket's key (stored under "tb:") and matched keys that only start alike.
 */
final class RateLimiter
{
    private ?\Redis $client = null;

    /**
     * @param \Redis|\Closure(): \Redis $redis a closure connects on first use, so building the API (which holds the
     *        dispatcher) never needs Redis: the health check must answer while Redis is down
     */
    public function __construct(
        private readonly \Redis|\Closure $redis,
        private readonly string $prefix = 'mk:rl:',
        private readonly ?Clock $clock = null,
    ) {
    }

    /** Unix seconds with microseconds, from the clock when one is given (the application's; a test's frozen one). */
    private function now(): float
    {
        return $this->clock === null ? microtime(true) : (float) $this->clock->now()->format('U.u');
    }

    private function redis(): \Redis
    {
        return $this->client ??= $this->redis instanceof \Closure ? ($this->redis)() : $this->redis;
    }

    /**
     * Fixed-window counter. Returns [allowed, remaining, resetInSeconds]. $now is Unix seconds, the system's by default
     * (the application's clock where the caller passes it, so a test's frozen clock decides the window).
     *
     * @return array{0: bool, 1: int, 2: int}
     */
    public function hit(string $key, int $limit, int $windowSeconds, ?int $now = null): array
    {
        $now ??= time();
        $window = intdiv($now, $windowSeconds);
        $redisKey = $this->prefix . $key . ':' . $window;
        $count = (int) $this->redis()->incr($redisKey);
        if ($count === 1) {
            $this->redis()->expire($redisKey, $windowSeconds + 1);
        }
        $reset = ($window + 1) * $windowSeconds - $now;
        return [$count <= $limit, max(0, $limit - $count), max(1, $reset)];
    }

    /**
     * Takes one hit() back, in the window that held $now (Unix seconds: the $now that hit() was given). A window that is
     * over, or holds nothing, stays as it is: a count never goes below zero, and no key is made without an end.
     */
    public function giveBack(string $key, int $windowSeconds, int $now): void
    {
        $script = "local n = tonumber(redis.call('GET', KEYS[1])) "
            . "if n and n > 0 then return redis.call('DECR', KEYS[1]) end "
            . 'return 0';
        $this->redis()->eval($script, [$this->prefix . $key . ':' . intdiv($now, $windowSeconds)], 1);
    }

    /**
     * Fixed-window count without a limit: how many times $key was counted in the window that holds $now (Unix seconds,
     * the system's by default), this time included. For a pattern that is to be seen, not refused.
     */
    public function count(string $key, int $windowSeconds, ?int $now = null): int
    {
        $redisKey = $this->prefix . $key . ':' . intdiv($now ?? time(), $windowSeconds);
        $count = (int) $this->redis()->incr($redisKey);
        if ($count === 1) {
            $this->redis()->expire($redisKey, $windowSeconds + 1);
        }
        return $count;
    }

    /**
     * Token bucket with a per-second refill. Returns how many permits were granted (0..$wanted).
     * Used for provider send rates: acquire(key, wanted, ratePerSecond, burst). The bucket refills by the
     * limiter's clock, so a test that moves its frozen clock decides the refill, not how fast the machine is.
     */
    public function acquire(string $key, int $wanted, float $ratePerSecond, int $burst): int
    {
        $script = 'local key = KEYS[1] '
            . 'local now = tonumber(ARGV[1]) '
            . 'local rate = tonumber(ARGV[2]) '
            . 'local burst = tonumber(ARGV[3]) '
            . 'local wanted = tonumber(ARGV[4]) '
            . "local data = redis.call('HMGET', key, 'tokens', 'ts') "
            . 'local tokens = tonumber(data[1]) '
            . 'local ts = tonumber(data[2]) '
            . 'if tokens == nil then tokens = burst; ts = now end '
            . 'local elapsed = math.max(0, now - ts) '
            . 'tokens = math.min(burst, tokens + elapsed * rate) '
            . 'local granted = math.min(wanted, math.floor(tokens)) '
            . 'tokens = tokens - granted '
            . "redis.call('HSET', key, 'tokens', tokens, 'ts', now) "
            . "redis.call('EXPIRE', key, 3600) "
            . 'return granted';
        $result = $this->redis()->eval($script, [$this->prefix . 'tb:' . $key, sprintf('%.6F', $this->now()), (string) $ratePerSecond, (string) $burst, (string) $wanted], 1);
        return (int) $result;
    }

    /** Forgets a key: its token bucket and every window of its counter (not the keys that only start alike). */
    public function reset(string $key): void
    {
        $this->redis()->del($this->prefix . 'tb:' . $key);
        $iterator = null;
        while (($keys = $this->redis()->scan($iterator, $this->prefix . $key . ':*', 100)) !== false) {
            if ($keys !== []) {
                $this->redis()->del(...$keys);
            }
            if ($iterator === 0) {
                break;
            }
        }
    }
}
