<?php

declare(strict_types=1);

namespace Mailkern\Jobs\Tasks;

use Mailkern\Jobs\ScheduledTask;
use Mailkern\Shared\Outbox\Outbox;
use Mailkern\Shared\Outbox\OutboxDispatcher;

/**
 * At every scheduler tick (15 seconds): fan pending outbox events out to their subscribers (the tenants'
 * webhook endpoints), a batch at a time while there are more, and prune dispatched events older than seven
 * days. HeySender ran its dispatcher as a job; here the scheduler does, since a batch only writes rows.
 */
final class OutboxDispatchTask implements ScheduledTask
{
    public const int KEEP_DAYS = 7;
    private const int BATCH = 200;
    private const int MAX_BATCHES = 10;

    public function __construct(private readonly Outbox $outbox, private readonly OutboxDispatcher $dispatcher)
    {
    }

    public function name(): string
    {
        return 'outbox.dispatch';
    }

    public function intervalSeconds(): int
    {
        return 15;
    }

    public function run(\DateTimeImmutable $now): string
    {
        $dispatched = 0;
        $failed = 0;
        for ($i = 0; $i < self::MAX_BATCHES; $i++) {
            $out = $this->dispatcher->dispatchBatch(self::BATCH);
            $dispatched += $out['dispatched'];
            $failed += $out['failed'];
            if ($out['dispatched'] + $out['failed'] < self::BATCH) {
                break;
            }
        }
        $pruned = $this->outbox->prune($now->modify('-' . self::KEEP_DAYS . ' days'));
        return "dispatched $dispatched, failed $failed, pruned $pruned";
    }
}
