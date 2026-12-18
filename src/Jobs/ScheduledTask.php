<?php

declare(strict_types=1);

namespace Mailkern\Jobs;

/**
 * A task the scheduler runs on a fixed interval. Copied from HeySender (Jobs/ScheduledTask) without its
 * cron expressions: Mailkern's tasks run every N seconds, which needs no cron parser dependency.
 */
interface ScheduledTask
{
    public function name(): string;

    public function intervalSeconds(): int;

    /** Do the work or enqueue jobs. Return a short summary for the run log. */
    public function run(\DateTimeImmutable $now): string;
}
