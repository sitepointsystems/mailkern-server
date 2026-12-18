<?php

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\LiveCheck\Waiter;

/** Time for the live check in tests: sleeping only moves the clock on, and an optional hook runs at each sleep. */
final class FakeWaiter implements Waiter
{
    public int $slept = 0;
    public int $sleeps = 0;

    /** @var \Closure(int): void|null */
    private ?\Closure $onSleep;

    /** @param (callable(int): void)|null $onSleep called after each sleep with the seconds slept */
    public function __construct(private float $now = 1796454000.0, ?callable $onSleep = null)
    {
        $this->onSleep = $onSleep === null ? null : \Closure::fromCallable($onSleep);
    }

    public function now(): float
    {
        return $this->now;
    }

    public function sleep(int $seconds): void
    {
        $this->now += $seconds;
        $this->slept += $seconds;
        $this->sleeps++;
        if ($this->onSleep !== null) {
            ($this->onSleep)($seconds);
        }
    }
}
