<?php

declare(strict_types=1);

namespace Mailkern\Jobs;

use Mailkern\Kernel\Logger;

/** What a handler gets besides the job: lease heartbeat, cancel checks and a logger. Copied from HeySender. */
final class JobContext
{
    private bool $leaseLost = false;
    private float $lastHeartbeat;

    public function __construct(
        private readonly JobQueue $queue,
        private readonly Job $job,
        private readonly string $worker,
        public readonly Logger $logger,
        private readonly int $heartbeatEverySeconds = 20,
    ) {
        $this->lastHeartbeat = microtime(true);
    }

    /** The worker running the job, as it holds the lease. */
    public function worker(): string
    {
        return $this->worker;
    }

    /** Extend the lease if enough time passed. Cheap to call in a tight loop. */
    public function heartbeat(): void
    {
        if (microtime(true) - $this->lastHeartbeat < $this->heartbeatEverySeconds) {
            return;
        }
        $this->lastHeartbeat = microtime(true);
        if (!$this->queue->heartbeat($this->job, $this->worker)) {
            $this->leaseLost = true;
        }
    }

    /** True when the job was cancelled or the lease was lost to another worker. */
    public function shouldStop(): bool
    {
        $this->heartbeat();
        if ($this->leaseLost) {
            return true;
        }
        return $this->queue->isCancelRequested($this->job);
    }

    public function leaseLost(): bool
    {
        return $this->leaseLost;
    }
}
