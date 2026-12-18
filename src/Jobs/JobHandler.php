<?php

declare(strict_types=1);

namespace Mailkern\Jobs;

/** Copied from HeySender (Jobs/JobHandler). */
interface JobHandler
{
    /**
     * Run the job. Return a result array to store on the job, or null. Throw to fail; throw
     * NonRetryableJobException to dead-letter immediately. Long handlers call $ctx->shouldStop()
     * between chunks.
     *
     * @return array<string, mixed>|null
     */
    public function handle(Job $job, JobContext $ctx): ?array;
}
