<?php

declare(strict_types=1);

namespace Mailkern\Jobs;

use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Ids;
use Mailkern\Kernel\Json;

/**
 * Durable jobs in MariaDB with leases, copied from HeySender (Jobs/JobQueue). Redis is only a wake-up
 * signal: a worker blocks on a list per lane and then claims from the table, so a Redis restart loses
 * nothing and a duplicate signal is harmless. Claims are atomic UPDATEs guarded by state and lease.
 * Changes: tenant_id instead of account and workspace, no outbox events (the outbox arrives with
 * webhooks), and pruneFinished() for the scheduled clean-up.
 */
final class JobQueue
{
    public function __construct(
        private readonly Connection $db,
        private readonly ?\Redis $redis,
        private readonly Clock $clock,
        private readonly int $leaseSeconds = 120,
    ) {
    }

    /**
     * @param array<string, mixed> $payload
     * @param array{lane?: string, priority?: int, available_at?: \DateTimeInterface, unique_key?: string, max_attempts?: int, tenant_id?: int|null} $options
     * @return string public job id
     */
    public function enqueue(string $type, array $payload, array $options = []): string
    {
        $lane = $options['lane'] ?? 'default';
        $publicId = Ids::make(Ids::JOB, $this->clock->now());
        $now = $this->db->now();
        $availableAt = isset($options['available_at']) ? $this->db->format($options['available_at']) : $now;
        $uniqueKey = $options['unique_key'] ?? null;
        if ($uniqueKey !== null) {
            $existing = $this->db->row('SELECT public_id, state FROM jobs WHERE unique_key = ?', [$uniqueKey]);
            if ($existing !== null && in_array((string) $existing['state'], ['queued', 'running'], true)) {
                return (string) $existing['public_id'];
            }
            if ($existing !== null) {
                $this->db->update('jobs', ['unique_key' => null], ['unique_key' => $uniqueKey]);
            }
        }
        $this->db->insert('jobs', [
            'public_id' => $publicId,
            'tenant_id' => $options['tenant_id'] ?? null,
            'type' => $type,
            'lane' => $lane,
            'payload' => Json::encode((object) $payload),
            'state' => 'queued',
            'priority' => $options['priority'] ?? 5,
            'available_at' => $availableAt,
            'attempts' => 0,
            'max_attempts' => $options['max_attempts'] ?? 5,
            'unique_key' => $uniqueKey,
            'created_at' => $now,
            'updated_at' => $now,
        ]);
        $this->signal($lane);
        return $publicId;
    }

    public function signal(string $lane): void
    {
        if ($this->redis === null) {
            return;
        }
        try {
            $this->redis->lPush($this->signalKey($lane), '1');
            $this->redis->lTrim($this->signalKey($lane), 0, 999);
        } catch (\RedisException) {
            // The worker polls the table anyway; a lost signal only costs latency.
        }
    }

    /**
     * Block for up to $seconds waiting for a signal on the lane, or on any of the lanes.
     *
     * @param string|list<string> $lanes
     */
    public function waitForSignal(string|array $lanes, int $seconds): void
    {
        if ($this->redis === null) {
            sleep(min($seconds, 1));
            return;
        }
        try {
            $this->redis->brPop(array_map(fn (string $lane): string => $this->signalKey($lane), (array) $lanes), $seconds);
        } catch (\RedisException) {
            sleep(1);
        }
    }

    /** Claim the next runnable job on a lane for this worker, or null when nothing is due. */
    public function claim(string $lane, string $worker): ?Job
    {
        $now = $this->db->now();
        $lease = $this->db->format($this->clock->now()->modify("+{$this->leaseSeconds} seconds"));
        $candidate = $this->db->row(
            "SELECT id FROM jobs WHERE lane = ? AND state = 'queued' AND available_at <= ? ORDER BY priority ASC, available_at ASC, id ASC LIMIT 1",
            [$lane, $now],
        );
        if ($candidate === null) {
            return null;
        }
        $updated = $this->db->execute(
            "UPDATE jobs SET state = 'running', lease_until = ?, lease_owner = ?, attempts = attempts + 1, started_at = COALESCE(started_at, ?), updated_at = ? WHERE id = ? AND state = 'queued'",
            [$lease, $worker, $now, $now, (int) $candidate['id']],
        );
        if ($updated === 0) {
            return null;
        }
        $row = $this->db->row('SELECT * FROM jobs WHERE id = ?', [(int) $candidate['id']]);
        if ($row === null) {
            return null;
        }
        $this->db->insert('job_attempts', [
            'job_id' => (int) $row['id'],
            'attempt' => (int) $row['attempts'],
            'worker' => mb_substr($worker, 0, 80),
            'status' => 'running',
            'started_at' => $now,
        ]);
        return Job::fromRow($row);
    }

    /** Extend the lease while a long job is still making progress. False when the lease was lost. */
    public function heartbeat(Job $job, string $worker): bool
    {
        $lease = $this->db->format($this->clock->now()->modify("+{$this->leaseSeconds} seconds"));
        return $this->db->execute(
            "UPDATE jobs SET lease_until = ?, updated_at = ? WHERE id = ? AND state = 'running' AND lease_owner = ?",
            [$lease, $this->db->now(), $job->id, $worker],
        ) === 1;
    }

    public function isCancelRequested(Job $job): bool
    {
        return (int) $this->db->value('SELECT cancel_requested FROM jobs WHERE id = ?', [$job->id]) === 1;
    }

    /** @param array<string, mixed>|null $result */
    public function complete(Job $job, string $worker, ?array $result = null): void
    {
        $now = $this->db->now();
        $this->db->execute(
            "UPDATE jobs SET state = 'completed', result = ?, lease_until = NULL, lease_owner = NULL, finished_at = ?, updated_at = ? WHERE id = ? AND lease_owner = ?",
            [$result === null ? null : Json::encode($result), $now, $now, $job->id, $worker],
        );
        $this->finishAttempt($job, 'completed', null);
    }

    public function cancel(Job $job, string $worker, string $reason): void
    {
        $now = $this->db->now();
        $this->db->execute(
            "UPDATE jobs SET state = 'cancelled', last_error = ?, lease_until = NULL, lease_owner = NULL, finished_at = ?, updated_at = ? WHERE id = ? AND lease_owner = ?",
            [$reason, $now, $now, $job->id, $worker],
        );
        $this->finishAttempt($job, 'released', $reason);
    }

    /** Record a failure: retry with backoff while attempts remain, otherwise dead-letter. Returns 'retry' or 'dead'. */
    public function fail(Job $job, string $worker, \Throwable $error, bool $retryable = true): string
    {
        $message = get_class($error) . ': ' . $error->getMessage();
        $now = $this->db->now();
        $this->finishAttempt($job, 'failed', $message);
        if ($retryable && $job->attempts < $job->maxAttempts) {
            $delay = min(1800, 15 * (2 ** ($job->attempts - 1))) + random_int(0, 5);
            $next = $this->db->format($this->clock->now()->modify("+{$delay} seconds"));
            $this->db->execute(
                "UPDATE jobs SET state = 'queued', available_at = ?, last_error = ?, lease_until = NULL, lease_owner = NULL, updated_at = ? WHERE id = ? AND lease_owner = ?",
                [$next, mb_substr($message, 0, 4000), $now, $job->id, $worker],
            );
            return 'retry';
        }
        $this->db->execute(
            "UPDATE jobs SET state = 'dead', last_error = ?, lease_until = NULL, lease_owner = NULL, finished_at = ?, updated_at = ? WHERE id = ? AND lease_owner = ?",
            [mb_substr($message, 0, 4000), $now, $now, $job->id, $worker],
        );
        $this->db->insert('dead_letters', [
            'job_id' => $job->id,
            'type' => $job->type,
            'payload' => Json::encode((object) $job->payload),
            'error' => mb_substr($message, 0, 4000),
            'created_at' => $now,
        ]);
        return 'dead';
    }

    /** Put expired leases back on the queue. Called by the scheduler. */
    public function recoverExpiredLeases(): int
    {
        $now = $this->db->now();
        return $this->db->execute(
            "UPDATE jobs SET state = 'queued', lease_until = NULL, lease_owner = NULL, last_error = CONCAT(COALESCE(last_error, ''), ' [lease expired]'), updated_at = ? WHERE state = 'running' AND lease_until IS NOT NULL AND lease_until < ?",
            [$now, $now],
        );
    }

    /**
     * Delete completed and cancelled jobs (their attempts go with them) that finished before $before,
     * in batches. Dead jobs stay: they are the evidence behind a dead letter.
     */
    public function pruneFinished(\DateTimeImmutable $before, int $batch = 1000): int
    {
        $total = 0;
        do {
            $deleted = $this->db->execute(
                "DELETE FROM jobs WHERE state IN ('completed','cancelled') AND finished_at < ? ORDER BY id LIMIT " . max(1, $batch),
                [$this->db->format($before)],
            );
            $total += $deleted;
        } while ($deleted === $batch);
        return $total;
    }

    private function signalKey(string $lane): string
    {
        return 'mk:jobs:signal:' . $lane;
    }

    private function finishAttempt(Job $job, string $status, ?string $error): void
    {
        $this->db->execute(
            'UPDATE job_attempts SET status = ?, error = ?, finished_at = ? WHERE job_id = ? AND attempt = ?',
            [$status, $error === null ? null : mb_substr($error, 0, 4000), $this->db->now(), $job->id, $job->attempts],
        );
    }
}
