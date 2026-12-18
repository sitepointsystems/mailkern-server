<?php

declare(strict_types=1);

namespace Mailkern\Shared\Outbox;

use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Ids;
use Mailkern\Kernel\Json;

/**
 * Transactional outbox. Domain code publishes inside the same transaction as its write; the dispatcher
 * task claims pending rows afterwards and fans them out to subscribers (the tenant's webhook endpoints).
 * Consumers are at-least-once and dedupe on event_id.
 *
 * Copied from HeySender (Shared/Outbox/Outbox, commit 8e7b90f). Renames: tenant_id for account_id and
 * workspace_id; message_id names the message an event is about, so erasing the message erases its events.
 * Added: prune() for dispatched rows.
 */
final class Outbox
{
    public const string PREFIX = 'evt';

    public function __construct(private readonly Connection $db, private readonly Clock $clock)
    {
    }

    /** @param array<string, mixed> $payload */
    public function publish(int $tenantId, string $eventType, string $aggregateType, string $aggregateId, array $payload, ?int $messageId = null): string
    {
        $eventId = Ids::make(self::PREFIX, $this->clock->now());
        $now = $this->db->now();
        $this->db->insert('outbox_events', [
            'event_id' => $eventId,
            'tenant_id' => $tenantId,
            'message_id' => $messageId,
            'event_type' => $eventType,
            'aggregate_type' => $aggregateType,
            'aggregate_id' => $aggregateId,
            'payload' => Json::encode((object) $payload),
            'state' => 'pending',
            'attempts' => 0,
            'next_attempt_at' => $now,
            'created_at' => $now,
        ]);
        return $eventId;
    }

    /**
     * Claim a batch of pending events by bumping next_attempt_at so a concurrent dispatcher skips them.
     *
     * @return list<array<string, mixed>>
     */
    public function claim(int $limit, int $leaseSeconds = 60): array
    {
        $now = $this->db->now();
        $rows = $this->db->rows(
            'SELECT id FROM outbox_events WHERE state = ? AND next_attempt_at <= ? ORDER BY id LIMIT ' . max(1, $limit),
            ['pending', $now],
        );
        if ($rows === []) {
            return [];
        }
        $ids = array_map(static fn (array $r): int => (int) $r['id'], $rows);
        $lease = $this->db->format($this->clock->now()->modify("+{$leaseSeconds} seconds"));
        $placeholders = implode(',', array_fill(0, count($ids), '?'));
        $claimed = $this->db->execute(
            "UPDATE outbox_events SET next_attempt_at = ?, attempts = attempts + 1 WHERE id IN ($placeholders) AND state = 'pending' AND next_attempt_at <= ?",
            array_merge([$lease], $ids, [$now]),
        );
        if ($claimed === 0) {
            return [];
        }
        return $this->db->rows("SELECT * FROM outbox_events WHERE id IN ($placeholders) AND next_attempt_at = ? ORDER BY id", array_merge($ids, [$lease]));
    }

    public function markDispatched(int $id): void
    {
        $this->db->update('outbox_events', ['state' => 'dispatched', 'dispatched_at' => $this->db->now(), 'last_error' => null], ['id' => $id]);
    }

    public function markFailed(int $id, int $attempts, string $error): void
    {
        $backoff = min(3600, 30 * (2 ** min($attempts, 7)));
        $state = $attempts >= 10 ? 'failed' : 'pending';
        $next = $this->db->format($this->clock->now()->modify("+{$backoff} seconds"));
        $this->db->update('outbox_events', ['state' => $state, 'next_attempt_at' => $next, 'last_error' => mb_substr($error, 0, 2000)], ['id' => $id]);
    }

    public function pendingCount(): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM outbox_events WHERE state = ?', ['pending']);
    }

    public function oldestPendingAgeSeconds(): ?int
    {
        $oldest = $this->db->value('SELECT MIN(created_at) FROM outbox_events WHERE state = ?', ['pending']);
        if ($oldest === null) {
            return null;
        }
        return max(0, $this->clock->now()->getTimestamp() - (new \DateTimeImmutable((string) $oldest, new \DateTimeZone('UTC')))->getTimestamp());
    }

    /** Delete dispatched events older than $before, a batch at a time. Returns how many went. */
    public function prune(\DateTimeImmutable $before, int $batch = 1000): int
    {
        return $this->db->execute("DELETE FROM outbox_events WHERE state = 'dispatched' AND dispatched_at < ? LIMIT " . max(1, $batch), [$this->db->format($before)]);
    }
}
