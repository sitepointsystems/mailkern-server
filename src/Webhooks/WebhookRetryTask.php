<?php

declare(strict_types=1);

namespace Mailkern\Webhooks;

use Mailkern\Jobs\ScheduledTask;

/**
 * Every 30 seconds: enqueue a delivery job for every pending delivery whose retry time has come and whose
 * endpoint delivers. Copied from HeySender (Integrations/Webhooks/WebhookRetryTask, commit 8e7b90f); the
 * interval instead of the "@every:30" cron expression (Mailkern's scheduler has none).
 */
final class WebhookRetryTask implements ScheduledTask
{
    public function __construct(private readonly WebhookService $webhooks)
    {
    }

    public function name(): string
    {
        return 'webhooks.retry';
    }

    public function intervalSeconds(): int
    {
        return 30;
    }

    public function run(\DateTimeImmutable $now): string
    {
        $ids = $this->webhooks->dueDeliveryIds();
        foreach ($ids as $id) {
            $this->webhooks->enqueueDelivery($id);
        }
        return count($ids) . ' deliveries enqueued';
    }
}
