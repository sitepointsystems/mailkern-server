<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Health\Heartbeat;
use Mailkern\Jobs\Handlers\PruneJobsHandler;
use Mailkern\Jobs\Job;
use Mailkern\Jobs\JobContext;
use Mailkern\Jobs\JobHandler;
use Mailkern\Jobs\JobRegistry;
use Mailkern\Jobs\NonRetryableJobException;
use Mailkern\Jobs\Scheduler;
use Mailkern\Jobs\Tasks\PruneJobsTask;
use Mailkern\Jobs\Tasks\RecoverLeasesTask;
use Mailkern\Jobs\Worker;
use Mailkern\Kernel\Logger;
use Mailkern\Tests\Support\IntegrationTestCase;
use Mailkern\Users\PasswordTokenRepository;

/** The queue, the worker and the scheduler against the real database and Redis. */
final class JobsTest extends IntegrationTestCase
{
    private Logger $logger;

    protected function setUp(): void
    {
        parent::setUp();
        $stream = fopen('php://memory', 'w+b');
        self::assertIsResource($stream);
        $this->logger = new Logger('debug', $stream);
    }

    public function testTwoWorkersClaimOneJobOnce(): void
    {
        $queue = $this->services->queue();
        $queue->enqueue('example.noop', ['n' => 1]);
        $first = $queue->claim('default', 'worker-a');
        $second = $queue->claim('default', 'worker-b');
        self::assertNotNull($first);
        self::assertNull($second);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM job_attempts WHERE worker = 'worker-a'"));
    }

    public function testAUniqueKeyEnqueuesOnceWhileTheJobIsOpen(): void
    {
        $queue = $this->services->queue();
        $a = $queue->enqueue('example.noop', [], ['unique_key' => 'only-one']);
        $b = $queue->enqueue('example.noop', [], ['unique_key' => 'only-one']);
        self::assertSame($a, $b);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM jobs'));
    }

    public function testAWorkerRunsAJobToCompletionAndStoresItsResult(): void
    {
        $queue = $this->services->queue();
        $id = $queue->enqueue('example.double', ['n' => 21]);
        self::assertSame(1, $this->worker(['example.double' => new DoubleHandler()])->run(drain: true));
        $row = $this->db->row('SELECT state, result, finished_at FROM jobs WHERE public_id = ?', [$id]);
        self::assertSame('completed', $row['state']);
        self::assertSame(['doubled' => 42], json_decode((string) $row['result'], true));
        self::assertNotNull($row['finished_at']);
        self::assertSame('completed', $this->db->value('SELECT status FROM job_attempts'));
    }

    /** One worker serves the delivery lane first and the default lane after it, as bin/worker runs it in production. */
    public function testAWorkerServesSeveralLanesInOrder(): void
    {
        $queue = $this->services->queue();
        $default = $queue->enqueue('example.double', ['n' => 1]);
        $delivery = $queue->enqueue('example.double', ['n' => 2], ['lane' => 'delivery']);
        $queue->enqueue('example.double', ['n' => 3], ['lane' => 'reports']);
        $registry = new JobRegistry();
        $registry->register('example.double', fn (): JobHandler => new DoubleHandler());
        $worker = new Worker($queue, $registry, $this->db, $this->logger, Heartbeat::forRole('worker'), ['delivery', 'default'], 'test-worker');
        self::assertSame(2, $worker->run(drain: true));
        $finished = $this->db->column('SELECT j.public_id FROM job_attempts a JOIN jobs j ON j.id = a.job_id ORDER BY a.id');
        self::assertSame([$delivery, $default], $finished, 'the delivery lane is served first');
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM jobs WHERE lane = 'reports' AND state = 'queued'"), 'a lane the worker does not serve is left alone');
    }

    public function testAFailingJobRetriesWithBackoffThenGoesToTheDeadLetters(): void
    {
        $queue = $this->services->queue();
        $id = $queue->enqueue('example.fail', [], ['max_attempts' => 2]);
        $worker = $this->worker(['example.fail' => new FailingHandler(new \RuntimeException('provider down'))]);

        $worker->run(drain: true);
        $row = $this->db->row('SELECT state, available_at, attempts FROM jobs WHERE public_id = ?', [$id]);
        self::assertSame(['queued', 1], [$row['state'], (int) $row['attempts']]);
        self::assertGreaterThan($this->db->now(), (string) $row['available_at'], 'The retry waits.');

        $this->clock->advance('PT1H');
        $worker->run(drain: true);
        self::assertSame('dead', $this->db->value('SELECT state FROM jobs WHERE public_id = ?', [$id]));
        self::assertStringContainsString('provider down', (string) $this->db->value('SELECT error FROM dead_letters'));
    }

    public function testANonRetryableFailureAndAnUnknownTypeDeadLetterAtOnce(): void
    {
        $queue = $this->services->queue();
        $bad = $queue->enqueue('example.fail', []);
        $unknown = $queue->enqueue('example.unknown', []);
        $this->worker(['example.fail' => new FailingHandler(new NonRetryableJobException('bad payload'))])->run(drain: true);
        self::assertSame('dead', $this->db->value('SELECT state FROM jobs WHERE public_id = ?', [$bad]));
        self::assertSame('dead', $this->db->value('SELECT state FROM jobs WHERE public_id = ?', [$unknown]));
        self::assertStringContainsString("No handler is registered for job type 'example.unknown'", (string) $this->db->value('SELECT last_error FROM jobs WHERE public_id = ?', [$unknown]));
    }

    public function testAnExpiredLeaseGoesBackOnTheQueue(): void
    {
        $queue = $this->services->queue();
        $id = $queue->enqueue('example.noop', []);
        self::assertNotNull($queue->claim('default', 'dead-worker'));
        self::assertSame('requeued 0', (new RecoverLeasesTask($queue))->run($this->clock->now()), 'A live lease is left alone.');
        $this->clock->advance('PT10M');
        self::assertSame('requeued 1', (new RecoverLeasesTask($queue))->run($this->clock->now()));
        self::assertSame('queued', $this->db->value('SELECT state FROM jobs WHERE public_id = ?', [$id]));
    }

    public function testTheSchedulerRunsDueTasksOnTheirIntervalAndRecordsEachRun(): void
    {
        $scheduler = $this->scheduler();
        $scheduler->tick($this->clock->now());
        $this->clock->advance('PT30S');
        $scheduler->tick($this->clock->now());
        $this->clock->advance('PT31S');
        $scheduler->tick($this->clock->now());
        $runs = $this->db->rows('SELECT task, status FROM scheduler_runs ORDER BY id');
        self::assertSame([
            ['task' => 'jobs.recover_leases', 'status' => 'ok'],
            ['task' => 'jobs.prune', 'status' => 'ok'],
            ['task' => 'jobs.recover_leases', 'status' => 'ok'],
        ], $runs);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM jobs WHERE type = 'jobs.prune'"));
    }

    public function testOnlyOneSchedulerHoldsTheLock(): void
    {
        $other = new \Mailkern\Kernel\Services($this->configWith([]), $this->clock);
        self::assertTrue($this->db->lock(Scheduler::LOCK, 1));
        try {
            self::assertFalse($other->db()->lock(Scheduler::LOCK, 1));
        } finally {
            $this->db->unlock(Scheduler::LOCK);
        }
        self::assertTrue($other->db()->lock(Scheduler::LOCK, 1));
        $other->db()->unlock(Scheduler::LOCK);
    }

    public function testThePruneJobDeletesOnlyOldFinishedJobsAndKeepsDeadOnes(): void
    {
        $queue = $this->services->queue();
        $this->db->execute("INSERT INTO jobs (public_id, type, payload, state, available_at, finished_at, created_at, updated_at) VALUES
            ('job_old_completed', 'x', '{}', 'completed', '2026-11-01', '2026-11-01', '2026-11-01', '2026-11-01'),
            ('job_old_cancelled', 'x', '{}', 'cancelled', '2026-11-01', '2026-11-01', '2026-11-01', '2026-11-01'),
            ('job_old_dead', 'x', '{}', 'dead', '2026-11-01', '2026-11-01', '2026-11-01', '2026-11-01'),
            ('job_recent_completed', 'x', '{}', 'completed', '2026-12-01', '2026-12-01', '2026-12-01', '2026-12-01')");
        $this->db->execute("INSERT INTO scheduler_runs (task, status, started_at) VALUES ('old', 'ok', '2026-11-01'), ('recent', 'ok', '2026-12-02')");
        // Set-password links: one expired, one still valid (the clock stands at 2026-12-03 12:00).
        $this->db->execute("INSERT INTO users (id, public_id, email, name, password_hash, created_at, created_by_type, created_by_label, updated_at) VALUES
            (901, 'usr_A', 'a@example.com', 'A', '!unset:a', '2026-11-01', 'system', 'system', '2026-11-01'),
            (902, 'usr_B', 'b@example.com', 'B', '!unset:b', '2026-12-03', 'system', 'system', '2026-12-03')");
        $this->db->execute("INSERT INTO password_tokens (user_id, token_hash, created_at, expires_at) VALUES
            (901, REPEAT('a', 64), '2026-11-28 12:00:00', '2026-12-01 12:00:00'),
            (902, REPEAT('b', 64), '2026-12-03 11:00:00', '2026-12-06 11:00:00')");

        (new PruneJobsTask($queue))->run($this->clock->now());
        $this->worker([PruneJobsHandler::TYPE => new PruneJobsHandler($queue, $this->db, $this->clock, 14, new PasswordTokenRepository($this->db))])->run(drain: true);

        $left = array_map('strval', $this->db->column("SELECT public_id FROM jobs WHERE type = 'x' ORDER BY public_id"));
        self::assertSame(['job_old_dead', 'job_recent_completed'], $left);
        self::assertSame(['recent'], array_map('strval', $this->db->column('SELECT task FROM scheduler_runs')));
        $result = json_decode((string) $this->db->value("SELECT result FROM jobs WHERE type = 'jobs.prune'"), true);
        self::assertSame(2, $result['jobs_deleted']);
        self::assertSame(1, $result['set_password_links_deleted']);
        self::assertSame([902], array_map('intval', $this->db->column('SELECT user_id FROM password_tokens')));
    }

    public function testTheWorkerAndSchedulerKeepTheirHeartbeatsFresh(): void
    {
        $worker = Heartbeat::forRole('worker');
        $worker->beat(time() - 3600);
        $this->worker([])->run(drain: true);
        self::assertTrue($worker->isFresh(5));

        $scheduler = Heartbeat::forRole('scheduler');
        $scheduler->beat(time() - 3600);
        $this->scheduler()->tick($this->clock->now());
        self::assertTrue($scheduler->isFresh(5));
    }

    /** @param array<string, JobHandler> $handlers */
    private function worker(array $handlers): Worker
    {
        $registry = new JobRegistry();
        foreach ($handlers as $type => $handler) {
            $registry->register($type, fn (): JobHandler => $handler);
        }
        return new Worker($this->services->queue(), $registry, $this->db, $this->logger, Heartbeat::forRole('worker'), 'default', 'test-worker');
    }

    private function scheduler(): Scheduler
    {
        $scheduler = new Scheduler($this->db, $this->clock, $this->logger, Heartbeat::forRole('scheduler'));
        $scheduler->add(new RecoverLeasesTask($this->services->queue()));
        $scheduler->add(new PruneJobsTask($this->services->queue()));
        return $scheduler;
    }
}

final class DoubleHandler implements JobHandler
{
    public function handle(Job $job, JobContext $ctx): ?array
    {
        return ['doubled' => $job->int('n') * 2];
    }
}

final class FailingHandler implements JobHandler
{
    public function __construct(private readonly \Throwable $error)
    {
    }

    public function handle(Job $job, JobContext $ctx): ?array
    {
        throw $this->error;
    }
}
