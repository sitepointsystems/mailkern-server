<?php

declare(strict_types=1);

namespace Mailkern\Kernel;

/**
 * Connects to Redis on first use, so building the web kernel never needs Redis: /healthz must answer
 * 503 naming Redis when it is down, not fail while the services are being wired.
 */
final class RedisProvider
{
    private ?\Redis $redis = null;

    /** @param \Closure(): \Redis $connect */
    public function __construct(private readonly \Closure $connect)
    {
    }

    public static function of(\Redis $redis): self
    {
        $provider = new self(static fn (): \Redis => $redis);
        $provider->redis = $redis;
        return $provider;
    }

    public function get(): \Redis
    {
        return $this->redis ??= ($this->connect)();
    }
}
