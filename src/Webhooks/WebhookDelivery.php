<?php

declare(strict_types=1);

namespace Mailkern\Webhooks;

use Mailkern\Kernel\Json;
use Mailkern\Kernel\Time;

/**
 * One event delivered to one endpoint (R8a), with every attempt made. Append-only: nothing edits or deletes a
 * delivery; while it is pending, Mailkern records each attempt's outcome on it, and once it succeeded or was
 * exhausted it stays as it ended. Redeliver adds a new delivery of the same event (redeliveryOf).
 *
 * States: pending (an attempt is due at nextAttemptAt, or waits while its endpoint is paused, disabled or
 * deleted), succeeded (the endpoint answered 2xx), exhausted (WebhookService::MAX_ATTEMPTS attempts failed).
 *
 * The body arrives decrypted from the repository; it is null when it cannot be read (APP_KEY changed).
 */
final readonly class WebhookDelivery
{
    public const string PREFIX = 'whd';
    public const array STATES = ['pending', 'succeeded', 'exhausted'];
    public const array STATE_LABELS = ['pending' => 'Pending', 'succeeded' => 'Succeeded', 'exhausted' => 'Exhausted'];

    /** @param list<array{attempt: int, at: string, status: ?int, latency_ms: ?int, error: ?string}> $attempts */
    public function __construct(
        public int $id,
        public string $publicId,
        public int $tenantId,
        public int $endpointId,
        public string $endpointPublicId,
        public string $endpointUrl,
        public ?int $messageId,
        public ?string $messagePublicId,
        public string $eventId,
        public string $eventType,
        public ?string $redeliveryOf,
        public int $attempt,
        public string $state,
        public ?string $requestBody,
        public ?int $responseStatus,
        public ?string $responseExcerpt,
        public ?int $latencyMs,
        public ?string $error,
        public array $attempts,
        public string $nextAttemptAt,
        public ?string $deliveredAt,
        public string $createdAt,
        public string $createdByLabel,
        public string $updatedAt,
    ) {
    }

    /** @param array<string, mixed> $row a webhook_deliveries row joined with its endpoint and message */
    public static function fromRow(array $row, ?string $body): self
    {
        $int = static fn (string $k): ?int => ($row[$k] ?? null) === null ? null : (int) $row[$k];
        $text = static fn (string $k): ?string => ($row[$k] ?? null) === null ? null : (string) $row[$k];
        $log = ($row['attempts_log'] ?? null) === null ? [] : Json::decodeArray((string) $row['attempts_log']);
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['tenant_id'],
            (int) $row['endpoint_id'],
            (string) $row['endpoint_public_id'],
            (string) $row['endpoint_url'],
            $int('message_id'),
            $text('message_public_id'),
            (string) $row['event_id'],
            (string) $row['event_type'],
            $text('redelivery_of'),
            (int) $row['attempt'],
            (string) $row['state'],
            $body,
            $int('response_status'),
            $text('response_excerpt'),
            $int('latency_ms'),
            $text('error'),
            array_values(array_filter($log, 'is_array')),
            (string) $row['next_attempt_at'],
            $text('delivered_at'),
            (string) $row['created_at'],
            (string) $row['created_by_label'],
            (string) $row['updated_at'],
        );
    }

    /** @return array<string, mixed> */
    public function toApi(string $tenantPublicId): array
    {
        $body = $this->requestBody === null ? null : json_decode($this->requestBody, true);
        return [
            'id' => $this->publicId,
            'object' => 'webhook_delivery',
            'tenant_id' => $tenantPublicId,
            'endpoint_id' => $this->endpointPublicId,
            'endpoint_url' => $this->endpointUrl,
            'message_id' => $this->messagePublicId,
            'event_id' => $this->eventId,
            'event_type' => $this->eventType,
            'redelivery_of' => $this->redeliveryOf,
            'state' => $this->state,
            'attempt' => $this->attempt,
            'response_status' => $this->responseStatus,
            'response_excerpt' => $this->responseExcerpt,
            'latency_ms' => $this->latencyMs,
            'error' => $this->error,
            'attempts' => array_map(static fn (array $a): array => [
                'attempt' => (int) ($a['attempt'] ?? 0),
                'at' => Time::api(isset($a['at']) ? (string) $a['at'] : null),
                'status' => isset($a['status']) ? (int) $a['status'] : null,
                'latency_ms' => isset($a['latency_ms']) ? (int) $a['latency_ms'] : null,
                'error' => isset($a['error']) ? (string) $a['error'] : null,
            ], $this->attempts),
            'request_body' => is_array($body) ? $body : null,
            'next_attempt_at' => $this->state === 'pending' ? Time::api($this->nextAttemptAt) : null,
            'delivered_at' => Time::api($this->deliveredAt),
            'created_at' => Time::api($this->createdAt),
            'created_by' => $this->createdByLabel,
            'updated_at' => Time::api($this->updatedAt),
        ];
    }
}
