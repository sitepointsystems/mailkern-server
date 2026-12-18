<?php

declare(strict_types=1);

namespace Mailkern\Shared\Outbox;

/** Copied from HeySender (Shared/Outbox/OutboxSubscriber, commit 8e7b90f); tenant_id for the workspace. */
interface OutboxSubscriber
{
    /** Event type patterns this subscriber wants, e.g. "message.*" or "message.delivered". @return list<string> */
    public function subscribedTo(): array;

    /**
     * Handle one event. Must be idempotent on $event['event_id']. Throw to have the event retried.
     *
     * @param array{event_id: string, event_type: string, tenant_id: int, message_id: ?int, aggregate_type: string, aggregate_id: string, payload: array<string, mixed>, created_at: string} $event
     */
    public function handle(array $event): void;
}
