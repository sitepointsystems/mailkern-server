<?php

declare(strict_types=1);

namespace Mailkern\Kernel;

/** Copied from HeySender (Kernel/Clock). */
interface Clock
{
    public function now(): \DateTimeImmutable;
}
