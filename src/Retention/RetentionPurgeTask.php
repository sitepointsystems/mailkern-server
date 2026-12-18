<?php

declare(strict_types=1);

namespace Mailkern\Retention;

use Mailkern\Jobs\JobQueue;
use Mailkern\Jobs\ScheduledTask;

/**
 * Every hour: hand the retention purge (slice 13) to a worker. The unique key keeps one purge at a time
 * however often the scheduler ticks or restarts; a purge that stops at its batch limit goes on in the next run.
 */
final class RetentionPurgeTask implements ScheduledTask
{
    public function __construct(private readonly JobQueue $queue)
    {
    }

    public function name(): string
    {
        return RetentionPurgeHandler::TYPE;
    }

    public function intervalSeconds(): int
    {
        return 3600;
    }

    public function run(\DateTimeImmutable $now): string
    {
        $id = $this->queue->enqueue(RetentionPurgeHandler::TYPE, [], ['unique_key' => RetentionPurgeHandler::TYPE, 'lane' => 'default', 'max_attempts' => 3]);
        return 'enqueued ' . $id;
    }
}
