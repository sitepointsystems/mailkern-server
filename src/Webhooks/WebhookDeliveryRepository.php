<?php

declare(strict_types=1);

namespace Mailkern\Webhooks;

use Mailkern\Db\Connection;
use Mailkern\Db\Page;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Ids;
use Mailkern\Kernel\Json;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Shared\Crypto\Encryptor;

/**
 * The SQL of webhook_deliveries. The body is stored encrypted with the delivery's public id as context (it
 * carries the recipient's address) and decrypted here only. Rows are appended and never deleted here: only a
 * pending delivery's outcome moves (recordAttempt, resume). Erasing the endpoint, the message or the tenant
 * cascades them (foreign keys).
 */
final class WebhookDeliveryRepository
{
    private const string SELECT = 'SELECT d.*, e.public_id AS endpoint_public_id, e.url AS endpoint_url, m.public_id AS message_public_id'
        . ' FROM webhook_deliveries d JOIN webhook_endpoints e ON e.id = d.endpoint_id LEFT JOIN messages m ON m.id = d.message_id';

    public function __construct(private readonly Connection $db, private readonly Clock $clock, private readonly Encryptor $encryptor)
    {
    }

    /**
     * Record a pending delivery. An original delivery (no $redeliveryOf) is idempotent on (endpoint, event): a
     * redispatched outbox event returns the existing row's id.
     */
    public function add(WebhookEndpoint $endpoint, ?int $messageId, string $eventId, string $eventType, string $body, \DateTimeImmutable $nextAttemptAt, string $createdBy, ?string $redeliveryOf = null): int
    {
        if ($redeliveryOf === null) {
            $existing = $this->originalId($endpoint->id, $eventId);
            if ($existing !== null) {
                return $existing;
            }
        }
        $publicId = Ids::make(WebhookDelivery::PREFIX, $this->clock->now());
        $now = $this->db->now();
        try {
            return $this->db->insert('webhook_deliveries', [
                'public_id' => $publicId,
                'tenant_id' => $endpoint->tenantId,
                'endpoint_id' => $endpoint->id,
                'message_id' => $messageId,
                'event_id' => $eventId,
                'event_type' => $eventType,
                'redelivery_of' => $redeliveryOf,
                'attempt' => 0,
                'state' => 'pending',
                'request_body_encrypted' => $this->encryptor->encrypt($body, $publicId),
                'next_attempt_at' => $this->db->format($nextAttemptAt),
                'created_at' => $now,
                'created_by_label' => mb_substr($createdBy, 0, 254),
                'updated_at' => $now,
            ]);
        } catch (\PDOException $e) {
            if ((string) $e->getCode() === '23000' && $redeliveryOf === null) {
                $existing = $this->originalId($endpoint->id, $eventId);
                if ($existing !== null) {
                    return $existing;
                }
            }
            throw $e;
        }
    }

    private function originalId(int $endpointId, string $eventId): ?int
    {
        $id = $this->db->value('SELECT id FROM webhook_deliveries WHERE endpoint_id = ? AND original_key = ?', [$endpointId, $eventId]);
        return $id === null || $id === false ? null : (int) $id;
    }

    public function byId(int $id): ?WebhookDelivery
    {
        $row = $this->db->row(self::SELECT . ' WHERE d.id = ?', [$id]);
        return $row === null ? null : $this->hydrate($row);
    }

    public function find(string $publicId, int $tenantId): ?WebhookDelivery
    {
        $row = $this->db->row(self::SELECT . ' WHERE d.public_id = ? AND d.tenant_id = ?', [$publicId, $tenantId]);
        return $row === null ? null : $this->hydrate($row);
    }

    /** The body exactly as signed and sent. */
    public function body(int $id): string
    {
        $row = $this->db->row('SELECT public_id, request_body_encrypted FROM webhook_deliveries WHERE id = ?', [$id]) ?? throw new \RuntimeException("Delivery $id does not exist.");
        return $this->encryptor->decrypt((string) $row['request_body_encrypted'], (string) $row['public_id']);
    }

    /**
     * An endpoint's deliveries, newest first.
     *
     * @return Page<WebhookDelivery>
     */
    public function list(int $tenantId, int $endpointId, int $limit, ?string $cursor, ?string $state, ?string $eventType, ?string $messageId = null): Page
    {
        $where = ['d.tenant_id = ?', 'd.endpoint_id = ?'];
        $params = [$tenantId, $endpointId];
        if ($state !== null) {
            $where[] = 'd.state = ?';
            $params[] = $state;
        }
        if ($eventType !== null) {
            $where[] = 'd.event_type = ?';
            $params[] = $eventType;
        }
        if ($messageId !== null) {
            $where[] = '(m.public_id = ? OR d.event_id = ? OR d.public_id = ?)';
            array_push($params, $messageId, $messageId, $messageId);
        }
        if ($cursor !== null) {
            $where[] = 'd.public_id < ?';
            $params[] = $cursor;
        }
        $rows = $this->db->rows(self::SELECT . ' WHERE ' . implode(' AND ', $where) . ' ORDER BY d.public_id DESC LIMIT ' . ($limit + 1), $params);
        $next = null;
        if (count($rows) > $limit) {
            array_pop($rows);
            $next = (string) $rows[count($rows) - 1]['public_id'];
        }
        return new Page(array_map(fn (array $r): WebhookDelivery => $this->hydrate($r), $rows), $next);
    }

    /**
     * Store one attempt's outcome on a pending delivery and append it to the delivery's attempt log. Only a
     * pending delivery moves; returns false when it was not pending any more.
     *
     * @param array<string, mixed> $set
     * @param array{attempt: int, at: string, status: ?int, latency_ms: ?int, error: ?string}|null $entry
     */
    public function recordAttempt(int $id, array $set, ?array $entry): bool
    {
        if ($entry !== null) {
            $log = $this->db->value('SELECT attempts_log FROM webhook_deliveries WHERE id = ?', [$id]);
            $entries = $log === null || $log === false ? [] : Json::decodeArray((string) $log);
            $entries[] = $entry;
            $set['attempts_log'] = Json::encode(array_slice(array_values($entries), -WebhookService::MAX_ATTEMPTS));
        }
        $set['updated_at'] = $this->db->now();
        return $this->db->update('webhook_deliveries', $set, ['id' => $id, 'state' => 'pending']) === 1;
    }

    /**
     * Pending deliveries due now whose endpoint delivers (active, not deleted) and whose tenant is live.
     *
     * @return list<int>
     */
    public function dueIds(int $limit): array
    {
        return array_map('intval', $this->db->column(
            "SELECT d.id FROM webhook_deliveries d JOIN webhook_endpoints e ON e.id = d.endpoint_id JOIN tenants t ON t.id = d.tenant_id LEFT JOIN tenants tp ON tp.id = t.parent_tenant_id"
            . " WHERE d.state = 'pending' AND d.next_attempt_at <= ? AND e.state = 'active' AND e.deleted_at IS NULL AND t.deleted_at IS NULL AND tp.deleted_at IS NULL"
            . ' ORDER BY d.next_attempt_at LIMIT ' . max(1, $limit),
            [$this->db->now()],
        ));
    }

    /**
     * Make an endpoint's pending deliveries due now (restore or resume): the wait they had is over.
     *
     * @return list<int> their ids
     */
    public function resume(int $endpointId): array
    {
        $ids = array_map('intval', $this->db->column("SELECT id FROM webhook_deliveries WHERE endpoint_id = ? AND state = 'pending'", [$endpointId]));
        if ($ids !== []) {
            $this->db->execute("UPDATE webhook_deliveries SET next_attempt_at = ?, error = NULL, updated_at = ? WHERE endpoint_id = ? AND state = 'pending'", [$this->db->now(), $this->db->now(), $endpointId]);
        }
        return $ids;
    }

    /** @return array{all: int, pending: int} */
    public function countsOfEndpoint(int $endpointId): array
    {
        $row = $this->db->row("SELECT COUNT(*) AS n, COALESCE(SUM(state = 'pending'), 0) AS p FROM webhook_deliveries WHERE endpoint_id = ?", [$endpointId]) ?? [];
        return ['all' => (int) ($row['n'] ?? 0), 'pending' => (int) ($row['p'] ?? 0)];
    }

    public function countOfMessage(int $messageId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries WHERE message_id = ?', [$messageId]);
    }

    /** @param array<string, mixed> $row */
    private function hydrate(array $row): WebhookDelivery
    {
        try {
            $body = $this->encryptor->decrypt((string) $row['request_body_encrypted'], (string) $row['public_id']);
        } catch (CryptoException) {
            $body = null;
        }
        return WebhookDelivery::fromRow($row, $body);
    }
}
