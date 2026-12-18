<?php

declare(strict_types=1);

namespace Mailkern\Shared\Outbox;

use Mailkern\Kernel\Json;
use Mailkern\Kernel\Logger;

/**
 * Fans claimed outbox events out to subscribers. One failing subscriber retries the event; the rest still run.
 * Copied from HeySender (Shared/Outbox/OutboxDispatcher, commit 8e7b90f): tenant_id and message_id for the
 * account and workspace, Mailkern's Logger for PSR-3's.
 */
final class OutboxDispatcher
{
    /** @var list<OutboxSubscriber> */
    private array $subscribers = [];

    public function __construct(private readonly Outbox $outbox, private readonly Logger $logger)
    {
    }

    public function subscribe(OutboxSubscriber $subscriber): void
    {
        $this->subscribers[] = $subscriber;
    }

    /** @return array{dispatched: int, failed: int} */
    public function dispatchBatch(int $limit = 200): array
    {
        $dispatched = 0;
        $failed = 0;
        foreach ($this->outbox->claim($limit) as $row) {
            $event = [
                'event_id' => (string) $row['event_id'],
                'event_type' => (string) $row['event_type'],
                'tenant_id' => (int) $row['tenant_id'],
                'message_id' => $row['message_id'] === null ? null : (int) $row['message_id'],
                'aggregate_type' => (string) $row['aggregate_type'],
                'aggregate_id' => (string) $row['aggregate_id'],
                'payload' => Json::decodeObject((string) $row['payload']),
                'created_at' => (string) $row['created_at'],
            ];
            $errors = [];
            foreach ($this->subscribers as $subscriber) {
                if (!$this->matches($subscriber, $event['event_type'])) {
                    continue;
                }
                try {
                    $subscriber->handle($event);
                } catch (\Throwable $e) {
                    $errors[] = $subscriber::class . ': ' . $e->getMessage();
                    $this->logger->error('outbox subscriber failed', ['event' => $event['event_id'], 'type' => $event['event_type'], 'subscriber' => $subscriber::class, 'error' => $e->getMessage()]);
                }
            }
            if ($errors === []) {
                $this->outbox->markDispatched((int) $row['id']);
                $dispatched++;
            } else {
                $this->outbox->markFailed((int) $row['id'], (int) $row['attempts'], implode(' | ', $errors));
                $failed++;
            }
        }
        return ['dispatched' => $dispatched, 'failed' => $failed];
    }

    private function matches(OutboxSubscriber $subscriber, string $type): bool
    {
        foreach ($subscriber->subscribedTo() as $pattern) {
            if ($pattern === '*' || $pattern === $type) {
                return true;
            }
            if (str_ends_with($pattern, '.*') && str_starts_with($type, substr($pattern, 0, -1))) {
                return true;
            }
        }
        return false;
    }

    /** @return list<OutboxSubscriber> */
    public function subscribers(): array
    {
        return $this->subscribers;
    }
}
