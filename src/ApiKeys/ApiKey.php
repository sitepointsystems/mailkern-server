<?php

declare(strict_types=1);

namespace Mailkern\ApiKeys;

use Mailkern\Kernel\Json;
use Mailkern\Kernel\Time;

/** An API key of a tenant. Only the HMAC of the secret is stored; the secret is shown once, at creation. */
final readonly class ApiKey
{
    /**
     * @param list<string> $scopes
     * @param list<string> $domainIds public ids of the sending domains a restricted key may send from
     */
    public function __construct(
        public int $id,
        public string $publicId,
        public int $tenantId,
        public string $name,
        public string $prefix,
        public array $scopes,
        public bool $domainRestricted,
        public array $domainIds,
        public ?string $expiresAt,
        public ?string $lastUsedAt,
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
        /** @var list<string> $scopes */
        $scopes = array_values(array_map('strval', (array) Json::decodeArray((string) $row['scopes'])));
        $domains = (string) ($row['domain_public_ids'] ?? '');
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['tenant_id'],
            (string) $row['name'],
            (string) $row['prefix'],
            $scopes,
            (bool) ($row['domain_restricted'] ?? false),
            $domains === '' ? [] : explode(',', $domains),
            $row['expires_at'] === null ? null : (string) $row['expires_at'],
            $row['last_used_at'] === null ? null : (string) $row['last_used_at'],
            (int) $row['version'],
            (string) $row['created_at'],
            (string) $row['created_by_label'],
            (string) $row['updated_at'],
            $row['deleted_at'] === null ? null : (string) $row['deleted_at'],
            $row['deleted_by_label'] === null ? null : (string) $row['deleted_by_label'],
        );
    }

    public function isDeleted(): bool
    {
        return $this->deletedAt !== null;
    }

    public function isExpired(\DateTimeImmutable $now): bool
    {
        return $this->expiresAt !== null && new \DateTimeImmutable($this->expiresAt, new \DateTimeZone('UTC')) <= $now;
    }

    /** @return array<string, mixed> */
    public function toApi(string $tenantPublicId): array
    {
        return [
            'id' => $this->publicId,
            'object' => 'api_key',
            'tenant_id' => $tenantPublicId,
            'name' => $this->name,
            'prefix' => $this->prefix,
            'scopes' => $this->scopes,
            'domains' => $this->domainRestricted ? $this->domainIds : null,
            'expires_at' => Time::api($this->expiresAt),
            'last_used_at' => Time::api($this->lastUsedAt),
            'version' => $this->version,
            'created_at' => Time::api($this->createdAt),
            'created_by' => $this->createdByLabel,
            'updated_at' => Time::api($this->updatedAt),
            'deleted_at' => Time::api($this->deletedAt),
            'deleted_by' => $this->deletedByLabel,
        ];
    }
}
