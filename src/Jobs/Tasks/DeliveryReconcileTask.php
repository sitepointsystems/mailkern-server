<?php

declare(strict_types=1);

namespace Mailkern\Jobs\Tasks;

use Mailkern\Jobs\ScheduledTask;
use Mailkern\Messages\Dispatcher;

/**
 * Every minute: recover messages whose worker died (an expired claim goes back to the queue) and apply the
 * timeout policy to messages still waiting for SES's feedback (Dispatcher::reconcile).
 *
 * Adapted from HeySender (Delivery/Tasks/DeliveryReconcileTask, commit 8e7b90f): without the SMTP connections'
 * 24-hour counter, which SES connections read from SES at their check.
 */
final class DeliveryReconcileTask implements ScheduledTask
{
    public function __construct(private readonly Dispatcher $dispatcher)
    {
    }

    public function name(): string
    {
        return 'delivery.reconcile';
    }

    public function intervalSeconds(): int
    {
        return 60;
    }

    public function run(\DateTimeImmutable $now): string
    {
        $out = $this->dispatcher->reconcile();
        return "requeued {$out['requeued']}, retried {$out['retried']}, failed {$out['failed']}";
    }
}
