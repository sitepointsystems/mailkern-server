<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/** Time for the polling loop: the real one in the script, a fake one in the tests. */
interface Waiter
{
    /** Seconds since the epoch. */
    public function now(): float;

    public function sleep(int $seconds): void;
}
