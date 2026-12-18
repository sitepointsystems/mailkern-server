<?php

declare(strict_types=1);

namespace Mailkern\Retention;

use Mailkern\Jobs\Job;
use Mailkern\Jobs\JobContext;
use Mailkern\Jobs\JobHandler;

/** The worker's side of retention (slice 13): one run over every tenant; see RetentionPurge. */
final class RetentionPurgeHandler implements JobHandler
{
    public const string TYPE = 'retention.purge';

    public function __construct(private readonly RetentionPurge $purge)
    {
    }

    public function handle(Job $job, JobContext $ctx): ?array
    {
        return $this->purge->run();
    }
}
