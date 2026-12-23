<?php

declare(strict_types=1);

namespace Mailkern\Jobs\Handlers;

use Mailkern\Auth\ViewAs;
use Mailkern\Db\Connection;
use Mailkern\Jobs\Job;
use Mailkern\Jobs\JobContext;
use Mailkern\Jobs\JobHandler;
use Mailkern\Jobs\JobQueue;
use Mailkern\Kernel\Clock;
use Mailkern\MailServer\MailboxWebSessions;

/**
 * Deletes completed and cancelled jobs, and scheduler run records, older than the retention period
 * (JOBS_RETENTION_DAYS, default 14). Dead jobs and dead letters are kept for inspection. Also ends, with an audit
 * event, every view-as past its time limit (work item #334), and deletes ended browser sessions of mailboxes (#687).
 * (The expired set-password links it deleted went with the links themselves, #1552.)
 */
final class PruneJobsHandler implements JobHandler
{
    public const string TYPE = 'jobs.prune';

    public function __construct(
        private readonly JobQueue $queue,
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly int $retentionDays,
        private readonly ?ViewAs $viewAs = null,
        private readonly ?MailboxWebSessions $webSessions = null,
    ) {
        if ($retentionDays < 1) {
            throw new \InvalidArgumentException('JOBS_RETENTION_DAYS must be at least 1.');
        }
    }

    public function handle(Job $job, JobContext $ctx): ?array
    {
        $before = $this->clock->now()->modify("-{$this->retentionDays} days");
        $jobs = $this->queue->pruneFinished($before);
        $runs = $this->db->execute("DELETE FROM scheduler_runs WHERE status <> 'running' AND started_at < ?", [$this->db->format($before)]);
        $viewAs = $this->viewAs?->endExpired() ?? 0;
        $web = $this->webSessions?->deleteEnded() ?? 0;
        return ['jobs_deleted' => $jobs, 'scheduler_runs_deleted' => $runs, 'view_as_ended' => $viewAs, 'mailbox_web_sessions_deleted' => $web, 'before' => $before->format(DATE_ATOM)];
    }
}
