<?php

declare(strict_types=1);

namespace Mailkern\Webhooks;

use Mailkern\Kernel\Json;
use Mailkern\Kernel\Time;

/**
 * A tenant's webhook endpoint (R8): where Mailkern posts the events it subscribes to, signed with its secret.
 *
 * state says whether deliveries go out: active; paused (a person paused it: no new deliveries, pending ones
 * wait); disabled (Mailkern stopped it after 50 failures in a row or three days of failing: likewise, until a
 * person resumes it). Soft delete pauses its pending deliveries as well, and restore resumes them.
 *
 * The secrets are kept encrypted on the row and never leave WebhookService except in the create and rotate
 * answers, once.
 */
final readonly class WebhookEndpoint
{
    public const array STATES = ['active', 'paused', 'disabled'];
    public const array STATE_LABELS = ['active' => 'Active', 'paused' => 'Paused', 'disabled' => 'Disabled'];

    /** @param list<string> $eventTypes @param array{pending: int, succeeded: int, exhausted: int} $deliveries */
    public function __construct(
        public int $id,
        public string $publicId,
        public int $tenantId,
        public string $url,
        public string $description,
        public array $eventTypes,
        public string $secretCurrentEncrypted,
        public ?string $secretPreviousEncrypted,
        public ?string $secretRotatedAt,
        public string $state,
        public ?string $disabledReason,
        public int $failureStreak,
        public ?string $failingSince,
        public ?string $lastSuccessAt,
        public ?string $lastFailureAt,
        public array $deliveries,
        public int $version,
        public string $createdAt,
        public string $createdByLabel,
        public string $updatedAt,
        public ?string $deletedAt,
        public ?string $deletedByLabel,
    ) {
    }

    /** @param array<string, mixed> $row */
    public static function fromRow(array $row): self
    {
        $date = static fn (string $k): ?string => ($row[$k] ?? null) === null ? null : (string) $row[$k];
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['tenant_id'],
            (string) $row['url'],
            (string) $row['description'],
            array_values(array_map('strval', Json::decodeArray((string) $row['event_types']))),
            (string) $row['secret_current_encrypted'],
            $date('secret_previous_encrypted'),
            $date('secret_rotated_at'),
            (string) $row['state'],
            $date('disabled_reason'),
            (int) $row['failure_streak'],
            $date('failing_since'),
            $date('last_success_at'),
            $date('last_failure_at'),
            [
                'pending' => (int) ($row['deliveries_pending'] ?? 0),
                'succeeded' => (int) ($row['deliveries_succeeded'] ?? 0),
                'exhausted' => (int) ($row['deliveries_exhausted'] ?? 0),
            ],
            (int) $row['version'],
            (string) $row['created_at'],
            (string) $row['created_by_label'],
            (string) $row['updated_at'],
            $date('deleted_at'),
            $date('deleted_by_label'),
        );
    }

    public function isDeleted(): bool
    {
        return $this->deletedAt !== null;
    }

    /** Whether new events reach it and its pending deliveries go out. */
    public function delivers(): bool
    {
        return $this->state === 'active' && !$this->isDeleted();
    }

    /** The host the endpoint posts to. */
    public function host(): string
    {
        return strtolower((string) (parse_url($this->url, PHP_URL_HOST) ?? ''));
    }

    /** The name a person types to confirm a permanent delete, and the title of its page. */
    public function name(): string
    {
        return $this->description !== '' ? $this->description : $this->host();
    }

    /** @return array<string, mixed> */
    public function toApi(string $tenantPublicId): array
    {
        return [
            'id' => $this->publicId,
            'object' => 'webhook_endpoint',
            'tenant_id' => $tenantPublicId,
            'name' => $this->name(),
            'url' => $this->url,
            'description' => $this->description,
            'event_types' => $this->eventTypes,
            'state' => $this->state,
            'disabled_reason' => $this->disabledReason,
            'failure_streak' => $this->failureStreak,
            'failing_since' => Time::api($this->failingSince),
            'secret_rotated_at' => Time::api($this->secretRotatedAt),
            'last_success_at' => Time::api($this->lastSuccessAt),
            'last_failure_at' => Time::api($this->lastFailureAt),
            'deliveries' => $this->deliveries,
            'active' => !$this->isDeleted(),
            'version' => $this->version,
            'created_at' => Time::api($this->createdAt),
            'created_by' => $this->createdByLabel,
            'updated_at' => Time::api($this->updatedAt),
            'deleted_at' => Time::api($this->deletedAt),
            'deleted_by' => $this->deletedByLabel,
        ];
    }
}
