<?php

declare(strict_types=1);

namespace Mailkern\Webhooks;

use Mailkern\Jobs\Job;
use Mailkern\Jobs\JobContext;
use Mailkern\Jobs\JobHandler;
use Mailkern\Jobs\NonRetryableJobException;

/**
 * One delivery attempt (WebhookService::JOB on the default lane). The job never retries itself: the delivery
 * row carries next_attempt_at and the webhooks.retry task enqueues a fresh job when it is due. Copied from
 * HeySender (Integrations/Webhooks/WebhookDeliveryJob, commit 8e7b90f).
 */
final class WebhookDeliveryJob implements JobHandler
{
    public function __construct(private readonly WebhookService $webhooks)
    {
    }

    public function handle(Job $job, JobContext $ctx): array
    {
        $deliveryId = $job->int('delivery_id');
        if ($deliveryId <= 0) {
            throw new NonRetryableJobException('webhook.deliver needs a delivery_id.');
        }
        try {
            $state = $this->webhooks->send($deliveryId);
        } catch (\PDOException $e) {
            throw $e; // a database problem is worth a retry
        } catch (\RuntimeException $e) {
            throw new NonRetryableJobException($e->getMessage());
        }
        return ['delivery_id' => $deliveryId, 'state' => $state];
    }
}
