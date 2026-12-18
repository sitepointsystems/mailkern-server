<?php

declare(strict_types=1);

namespace Mailkern\Audit;

use Mailkern\Kernel\Json;
use Mailkern\Kernel\Time;

/** One recorded change: who did what to which record, when and from where. Append-only. */
final readonly class AuditEvent
{
    /**
     * The detail fields that name the record, in the order they are tried (work item #709): the event's own words
     * at the time, so a record renamed or erased later still shows the name it had.
     */
    public const array NAME_KEYS = ['name', 'address', 'email', 'domain', 'url'];

    /** @param array<string, mixed> $detail */
    public function __construct(
        public int $id,
        public string $publicId,
        public ?string $tenantPublicId,
        public string $actorType,
        public string $actorLabel,
        public string $action,
        public string $targetType,
        public string $targetPublicId,
        public ?string $ip,
        public array $detail,
        public string $createdAt,
        public ?string $tenantName = null,
    ) {
    }

    /** @param array<string, mixed> $row */
    public static function fromRow(array $row): self
    {
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            isset($row['tenant_public_id']) ? (string) $row['tenant_public_id'] : null,
            (string) $row['actor_type'],
            (string) $row['actor_label'],
            (string) $row['action'],
            (string) $row['target_type'],
            (string) $row['target_public_id'],
            $row['ip'] === null ? null : (string) $row['ip'],
            Json::decodeObject((string) $row['detail']),
            (string) $row['created_at'],
            isset($row['tenant_name']) ? (string) $row['tenant_name'] : null,
        );
    }

    /**
     * The record's name as the event recorded it, or the tenant's current name when the record is the event's own
     * tenant; null when neither is known (the id is then all there is).
     */
    public function targetName(): ?string
    {
        foreach (self::NAME_KEYS as $key) {
            $v = $this->detail[$key] ?? null;
            if (is_string($v) && trim($v) !== '') {
                return mb_substr(trim($v), 0, 254);
            }
        }
        return $this->targetType === 'tenant' && $this->targetPublicId === $this->tenantPublicId ? $this->tenantName : null;
    }

    /** @return array<string, mixed> */
    public function toApi(): array
    {
        return [
            'id' => $this->publicId,
            'object' => 'audit_event',
            'tenant_id' => $this->tenantPublicId,
            'tenant_name' => $this->tenantName,
            'actor_type' => $this->actorType,
            'actor' => $this->actorLabel,
            'action' => $this->action,
            'target_type' => $this->targetType,
            'target_id' => $this->targetPublicId,
            'target_name' => $this->targetName(),
            'ip' => $this->ip,
            'detail' => (object) $this->detail,
            'created_at' => Time::api($this->createdAt),
        ];
    }
}
