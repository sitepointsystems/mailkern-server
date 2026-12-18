<?php

declare(strict_types=1);

namespace Mailkern\Jobs;

use Mailkern\Db\Connection;
use Mailkern\Health\Heartbeat;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Logger;

/**
 * Singleton scheduler, copied from HeySender (Jobs/Scheduler). Holds a database advisory lock while it
 * is active so only one instance ticks (a second one waits in standby and takes over when the first
 * dies), runs each task when its interval has passed, and records every run in scheduler_runs.
 * Changes: interval schedules only, and a heartbeat file for the container health check, written in
 * standby too, because a standby scheduler is healthy.
 */
final class Scheduler
{
    public const string LOCK = 'mailkern_scheduler';

    /** @var list<ScheduledTask> */
    private array $tasks = [];
    /** @var array<string, int> last run timestamp per task */
    private array $lastRun = [];
    private bool $stopping = false;

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly Logger $logger,
        private readonly Heartbeat $heartbeat,
    ) {
    }

    public function add(ScheduledTask $task): void
    {
        $this->tasks[] = $task;
    }

    public function stop(): void
    {
        $this->stopping = true;
    }

    /** @return list<string> */
    public function taskNames(): array
    {
        return array_map(static fn (ScheduledTask $t): string => $t->name(), $this->tasks);
    }

    public function run(int $tickSeconds = 15, int $maxRuntimeSeconds = 3600): void
    {
        if (function_exists('pcntl_async_signals')) {
            pcntl_async_signals(true);
            pcntl_signal(SIGTERM, fn () => $this->stop());
            pcntl_signal(SIGINT, fn () => $this->stop());
            // "docker stop" sends the image's STOPSIGNAL, SIGQUIT for the php-fpm base image (see Worker).
            pcntl_signal(SIGQUIT, fn () => $this->stop());
        }
        $startedAt = time();
        while (!$this->stopping && time() - $startedAt < $maxRuntimeSeconds) {
            $this->heartbeat->beat();
            if (!$this->db->lock(self::LOCK, 5)) {
                $this->logger->info('scheduler standby: another instance holds the lock');
                $this->sleep($tickSeconds);
                continue;
            }
            $this->logger->info('scheduler active', ['tasks' => $this->taskNames()]);
            try {
                while (!$this->stopping && time() - $startedAt < $maxRuntimeSeconds) {
                    $this->tick($this->clock->now());
                    $this->sleep($tickSeconds);
                }
            } finally {
                try {
                    $this->db->unlock(self::LOCK);
                } catch (\Throwable $e) {
                    $this->logger->warning('scheduler could not release its lock', ['exception' => $e]);
                }
            }
        }
        $this->logger->info('scheduler stopped');
    }

    /** Evaluate every task once against $now. Public so tests can drive it without the loop. */
    public function tick(\DateTimeImmutable $now): void
    {
        $this->heartbeat->beat();
        foreach ($this->tasks as $task) {
            $last = $this->lastRun[$task->name()] ?? null;
            if ($last !== null && $now->getTimestamp() - $last < max(1, $task->intervalSeconds())) {
                continue;
            }
            $this->lastRun[$task->name()] = $now->getTimestamp();
            $runId = $this->db->insert('scheduler_runs', ['task' => $task->name(), 'started_at' => $this->db->format($now), 'status' => 'running']);
            try {
                $detail = $task->run($now);
                $this->db->update('scheduler_runs', ['finished_at' => $this->db->now(), 'status' => 'ok', 'detail' => mb_substr($detail, 0, 4000)], ['id' => $runId]);
            } catch (\Throwable $e) {
                $this->db->update('scheduler_runs', ['finished_at' => $this->db->now(), 'status' => 'error', 'detail' => mb_substr($e->getMessage(), 0, 4000)], ['id' => $runId]);
                $this->logger->error('scheduled task failed', ['task' => $task->name(), 'exception' => $e]);
            }
        }
    }

    /** Sleep in one-second steps so SIGTERM is honoured quickly and the heartbeat stays fresh. */
    private function sleep(int $seconds): void
    {
        for ($i = 0; $i < $seconds && !$this->stopping; $i++) {
            sleep(1);
            $this->heartbeat->beat();
        }
    }
}
