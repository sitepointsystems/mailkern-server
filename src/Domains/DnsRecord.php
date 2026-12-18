<?php

declare(strict_types=1);

namespace Mailkern\Domains;

use Mailkern\Kernel\Time;

/** One DNS record a sending domain needs: what to publish, and what the last lookup saw. */
final readonly class DnsRecord
{
    public function __construct(
        public int $id,
        public string $publicId,
        public int $sendingDomainId,
        public string $purpose,
        public string $type,
        public string $name,
        public string $expectedValue,
        public bool $required,
        public string $status,
        public ?string $seenValue,
        public ?string $checkedAt,
        public int $position,
    ) {
    }

    /** @param array<string, mixed> $row */
    public static function fromRow(array $row): self
    {
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['sending_domain_id'],
            (string) $row['purpose'],
            (string) $row['type'],
            (string) $row['name'],
            (string) $row['expected_value'],
            (bool) $row['required'],
            (string) $row['status'],
            $row['seen_value'] === null ? null : (string) $row['seen_value'],
            $row['checked_at'] === null ? null : (string) $row['checked_at'],
            (int) $row['position'],
        );
    }

    /** @return array<string, mixed> */
    public function toApi(): array
    {
        return [
            'id' => $this->publicId,
            'purpose' => $this->purpose,
            'description' => DnsRecords::LABELS[$this->purpose] ?? $this->purpose,
            'type' => $this->type,
            'name' => $this->name,
            'value' => $this->expectedValue,
            'required' => $this->required,
            'status' => $this->status,
            'seen_value' => $this->seenValue,
            'checked_at' => Time::api($this->checkedAt),
        ];
    }
}
