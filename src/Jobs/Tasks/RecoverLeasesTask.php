<?php

declare(strict_types=1);

namespace Mailkern\Jobs\Tasks;

use Mailkern\Jobs\JobQueue;
use Mailkern\Jobs\ScheduledTask;

/** Every minute: jobs whose worker died (lease expired) go back on the queue. */
final class RecoverLeasesTask implements ScheduledTask
{
    public function __construct(private readonly JobQueue $queue)
    {
    }

    public function name(): string
    {
        return 'jobs.recover_leases';
    }

    public function intervalSeconds(): int
    {
        return 60;
    }

    public function run(\DateTimeImmutable $now): string
    {
        return 'requeued ' . $this->queue->recoverExpiredLeases();
    }
}
