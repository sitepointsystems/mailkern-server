<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

final class RealWaiter implements Waiter
{
    public function now(): float
    {
        return microtime(true);
    }

    public function sleep(int $seconds): void
    {
        if ($seconds > 0) {
            sleep($seconds);
        }
    }
}
