<?php

declare(strict_types=1);

namespace Mailkern\Jobs;

use Mailkern\Kernel\Json;

/** A row from the jobs table as a typed object. Copied from HeySender (Jobs/Job), tenant_id for workspace. */
final readonly class Job
{
    /** @param array<string, mixed> $payload */
    public function __construct(
        public int $id,
        public string $publicId,
        public string $type,
        public string $lane,
        public array $payload,
        public string $state,
        public int $attempts,
        public int $maxAttempts,
        public ?int $tenantId,
        public bool $cancelRequested,
        public ?string $leaseOwner,
    ) {
    }

    /** @param array<string, mixed> $row */
    public static function fromRow(array $row): self
    {
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (string) $row['type'],
            (string) $row['lane'],
            Json::decodeObject(isset($row['payload']) ? (string) $row['payload'] : null),
            (string) $row['state'],
            (int) $row['attempts'],
            (int) $row['max_attempts'],
            isset($row['tenant_id']) ? (int) $row['tenant_id'] : null,
            (bool) $row['cancel_requested'],
            isset($row['lease_owner']) ? (string) $row['lease_owner'] : null,
        );
    }

    public function int(string $key, int $default = 0): int
    {
        $value = $this->payload[$key] ?? $default;
        return is_numeric($value) ? (int) $value : $default;
    }
}
