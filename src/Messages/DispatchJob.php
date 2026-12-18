<?php

declare(strict_types=1);

namespace Mailkern\Messages;

use Mailkern\Jobs\Job;
use Mailkern\Jobs\JobContext;
use Mailkern\Jobs\JobHandler;
use Mailkern\Jobs\NonRetryableJobException;

/** The job that sends one message (Dispatcher::JOB on the delivery lane). Copied from HeySender (Delivery/Messages/DispatchJob, commit 8e7b90f). */
final class DispatchJob implements JobHandler
{
    public function __construct(private readonly Dispatcher $dispatcher)
    {
    }

    public function handle(Job $job, JobContext $ctx): array
    {
        $messageId = $job->int('message_id');
        if ($messageId <= 0) {
            throw new NonRetryableJobException('message.dispatch needs a message_id.');
        }
        return $this->dispatcher->dispatch($messageId, $ctx->worker());
    }
}
