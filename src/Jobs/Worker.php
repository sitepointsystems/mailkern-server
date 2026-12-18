<?php

declare(strict_types=1);

namespace Mailkern\Jobs;

use Mailkern\Db\Connection;
use Mailkern\Health\Heartbeat;
use Mailkern\Kernel\Logger;

/**
 * The worker loop, copied from HeySender (Jobs/Worker). Claims a job, runs its handler, records the outcome,
 * and drains cleanly on SIGTERM, SIGINT or SIGQUIT. Changes: the heartbeat is a file the container health
 * check reads; the process ends itself after $maxRuntimeSeconds or $recycleAfterJobs so a long-lived PHP
 * process never grows without bound (Docker's restart policy starts a fresh one); and one worker serves a
 * list of lanes, the first first (slice 7: the one worker of the stack serves "delivery" before "default",
 * and a dedicated delivery worker is a later choice, not a compose change now).
 */
final class Worker
{
    private bool $stopping = false;
    /** @var non-empty-list<string> */
    private readonly array $lanes;

    /** @param string|non-empty-list<string> $lanes */
    public function __construct(
        private readonly JobQueue $queue,
        private readonly JobRegistry $registry,
        private readonly Connection $db,
        private readonly Logger $logger,
        private readonly Heartbeat $heartbeat,
        string|array $lanes,
        private readonly string $workerId,
    ) {
        $lanes = array_values((array) $lanes);
        if ($lanes === []) {
            throw new \InvalidArgumentException('A worker needs at least one lane.');
        }
        $this->lanes = $lanes;
    }

    public function stop(): void
    {
        $this->stopping = true;
    }

    /**
     * Run until stopped. $drain: stop as soon as nothing is due (tests and one-shot runs).
     * Returns the number of jobs processed.
     */
    public function run(bool $drain = false, int $idleWaitSeconds = 5, int $recycleAfterJobs = 1000, int $maxRuntimeSeconds = 3600): int
    {
        $processed = 0;
        $this->stopping = false;
        $startedAt = time();
        if (function_exists('pcntl_async_signals')) {
            pcntl_async_signals(true);
            pcntl_signal(SIGTERM, fn () => $this->stop());
            pcntl_signal(SIGINT, fn () => $this->stop());
            // The php-fpm base image sets STOPSIGNAL SIGQUIT, so "docker stop" sends SIGQUIT. As PID 1,
            // PHP ignores any signal it has no handler for, and Docker would kill it mid-job.
            pcntl_signal(SIGQUIT, fn () => $this->stop());
        }
        $this->logger->info('worker started', ['lanes' => $this->lanes, 'worker' => $this->workerId]);
        while (!$this->stopping) {
            $this->heartbeat->beat();
            $job = $this->claimSafely();
            if ($job === null) {
                if ($drain) {
                    break;
                }
                $this->queue->waitForSignal($this->lanes, $idleWaitSeconds);
            } else {
                $this->runOne($job);
                $processed++;
            }
            if (!$drain && ($processed >= $recycleAfterJobs || time() - $startedAt >= $maxRuntimeSeconds)) {
                $this->logger->info('worker recycling', ['processed' => $processed, 'seconds' => time() - $startedAt]);
                break;
            }
        }
        $this->logger->info('worker stopped', ['lanes' => $this->lanes, 'worker' => $this->workerId, 'processed' => $processed]);
        return $processed;
    }

    public function runOne(Job $job): void
    {
        $started = microtime(true);
        $ctx = new JobContext($this->queue, $job, $this->workerId, $this->logger);
        try {
            if ($job->cancelRequested) {
                $this->queue->cancel($job, $this->workerId, 'Cancelled before it started.');
                return;
            }
            $result = $this->registry->handler($job->type)->handle($job, $ctx);
            if ($ctx->leaseLost()) {
                $this->logger->warning('job lease lost; result discarded', ['job' => $job->publicId]);
                return;
            }
            if ($this->queue->isCancelRequested($job)) {
                $this->queue->cancel($job, $this->workerId, 'Cancelled by request.');
            } else {
                $this->queue->complete($job, $this->workerId, $result);
            }
            $this->logger->info('job completed', ['job' => $job->publicId, 'type' => $job->type, 'ms' => (int) ((microtime(true) - $started) * 1000)]);
        } catch (\Throwable $e) {
            if ($e instanceof \PDOException && str_contains($e->getMessage(), 'server has gone away')) {
                $this->db->disconnect();
            }
            $outcome = $this->queue->fail($job, $this->workerId, $e, !$e instanceof NonRetryableJobException);
            $this->logger->error('job failed', ['job' => $job->publicId, 'type' => $job->type, 'outcome' => $outcome, 'exception' => $e]);
        }
    }

    private function claimSafely(): ?Job
    {
        try {
            foreach ($this->lanes as $lane) {
                $job = $this->queue->claim($lane, $this->workerId);
                if ($job !== null) {
                    return $job;
                }
            }
            return null;
        } catch (\PDOException $e) {
            $this->logger->error('claim failed; reconnecting', ['exception' => $e]);
            $this->db->disconnect();
            sleep(2);
            return null;
        }
    }
}
