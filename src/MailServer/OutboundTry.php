<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Shared\RateLimit\RateLimiter;

/**
 * One try that OutboundProbes let through and counted (#2221). When it works, succeeded() gives it back: its own count
 * and no other, once, in the hour it was counted in. A try that is not given back stays counted, so whatever goes wrong
 * on the way counts as a failure.
 */
final class OutboundTry
{
    /** @param list<string> $keys the limiter's keys that a success gives back; never the ceiling's */
    public function __construct(
        private readonly RateLimiter $limiter,
        private array $keys,
        private readonly int $countedAt,
    ) {
    }

    public function succeeded(): void
    {
        [$keys, $this->keys] = [$this->keys, []];
        try {
            foreach ($keys as $key) {
                $this->limiter->giveBack($key, OutboundProbes::WINDOW_SECONDS, $this->countedAt);
            }
        } catch (\Throwable) {
            // Redis went away meanwhile: the try stays counted, and what the person asked for still worked
        }
    }
}
