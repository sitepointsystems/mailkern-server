<?php

declare(strict_types=1);

namespace Mailkern\Jobs\Tasks;

use Mailkern\Jobs\Handlers\PruneJobsHandler;
use Mailkern\Jobs\JobQueue;
use Mailkern\Jobs\ScheduledTask;

/**
 * Every hour: hand the clean-up of old finished jobs to a worker. The unique key keeps one prune job
 * at a time however often the scheduler ticks or restarts.
 */
final class PruneJobsTask implements ScheduledTask
{
    public function __construct(private readonly JobQueue $queue)
    {
    }

    public function name(): string
    {
        return 'jobs.prune';
    }

    public function intervalSeconds(): int
    {
        return 3600;
    }

    public function run(\DateTimeImmutable $now): string
    {
        $id = $this->queue->enqueue(PruneJobsHandler::TYPE, [], ['unique_key' => PruneJobsHandler::TYPE, 'lane' => 'default', 'max_attempts' => 3]);
        return 'enqueued ' . $id;
    }
}
