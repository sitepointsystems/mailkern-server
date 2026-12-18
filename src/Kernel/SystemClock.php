<?php

declare(strict_types=1);

namespace Mailkern\Kernel;

/** Copied from HeySender (Kernel/SystemClock). */
final class SystemClock implements Clock
{
    public function now(): \DateTimeImmutable
    {
        return new \DateTimeImmutable('now', new \DateTimeZone('UTC'));
    }
}
