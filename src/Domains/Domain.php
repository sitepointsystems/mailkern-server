<?php

declare(strict_types=1);

namespace Mailkern\Domains;

use Mailkern\Kernel\Json;
use Mailkern\Kernel\Time;

/**
 * A domain a tenant sends from: an SES identity in the tenant's own account, reached through one of its SES
 * connections. The connection's public id, name, region and health come along from the repository's join.
 */
final readonly class Domain
{
    /** @param list<string> $dkimTokens */
    public function __construct(
        public int $id,
        public string $publicId,
        public int $tenantId,
        public int $sesConnectionId,
        public string $connectionPublicId,
        public string $connectionName,
        public string $connectionRegion,
        public bool $connectionUsable,
        public ?string $connectionDeletedAt,
        public string $domain,
        public string $state,
        public string $stateReason,
        public ?string $identityCreatedAt,
        public ?string $identityRegion,
        public ?string $identityStatus,
        public ?string $dkimStatus,
        public array $dkimTokens,
        public ?string $mailFromDomain,
        public ?string $mailFromStatus,
        public bool $mailFromSynced,
        public ?string $identityError,
        public ?string $verifiedAt,
        public ?string $lastCheckedAt,
        public ?string $lastError,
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
        $string = static fn (string $k): ?string => ($row[$k] ?? null) === null ? null : (string) $row[$k];
        $tokens = [];
        if (is_string($row['dkim_tokens'] ?? null) && $row['dkim_tokens'] !== '') {
            $tokens = array_values(array_map('strval', Json::decodeArray($row['dkim_tokens'])));
        }
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['tenant_id'],
            (int) $row['ses_connection_id'],
            (string) $row['connection_public_id'],
            (string) $row['connection_name'],
            (string) $row['connection_region'],
            (bool) $row['connection_usable'],
            $string('connection_deleted_at'),
            (string) $row['domain'],
            (string) $row['state'],
            (string) $row['state_reason'],
            $string('identity_created_at'),
            $string('identity_region'),
            $string('identity_status'),
            $string('dkim_status'),
            $tokens,
            $string('mail_from_domain'),
            $string('mail_from_status'),
            (bool) $row['mail_from_synced'],
            $string('identity_error'),
            $string('verified_at'),
            $string('last_checked_at'),
            $string('last_error'),
            (int) $row['version'],
            (string) $row['created_at'],
            (string) $row['created_by_label'],
            (string) $row['updated_at'],
            $string('deleted_at'),
            $string('deleted_by_label'),
        );
    }

    public function isDeleted(): bool
    {
        return $this->deletedAt !== null;
    }

    public function identityCreated(): bool
    {
        return $this->identityCreatedAt !== null;
    }

    /**
     * The records this domain needs now: DKIM from SES's tokens, MAIL FROM in the identity's region, DMARC.
     *
     * @return list<array{purpose: string, type: string, name: string, value: string, required: bool}>
     */
    public function expectedRecords(): array
    {
        return DnsRecords::expected($this->domain, $this->dkimTokens, $this->mailFromDomain, $this->identityRegion ?? $this->connectionRegion);
    }

    /**
     * The state these facts lead to, given the records as last looked up (DomainState::derive).
     *
     * @param list<DnsRecord> $records
     * @return array{state: string, reason: string}
     */
    public function derivedState(array $records): array
    {
        $dkim = array_values(array_filter($records, static fn (DnsRecord $r): bool => $r->purpose === 'dkim'));
        $found = count(array_filter($dkim, static fn (DnsRecord $r): bool => $r->status === 'found'));
        return DomainState::derive(
            $this->connectionUsable,
            $this->identityCreated(),
            $this->identityError,
            $this->dkimStatus,
            count($dkim),
            $found,
            $this->verifiedAt !== null,
        );
    }

    /**
     * @param list<DnsRecord> $records
     * @return array<string, mixed>
     */
    public function toApi(string $tenantPublicId, array $records): array
    {
        return [
            'id' => $this->publicId,
            'object' => 'domain',
            'tenant_id' => $tenantPublicId,
            'domain' => $this->domain,
            'ses_connection_id' => $this->connectionPublicId,
            'ses_connection_name' => $this->connectionName,
            'state' => $this->state,
            'state_reason' => $this->stateReason,
            'region' => $this->identityRegion ?? $this->connectionRegion,
            'identity_created_at' => Time::api($this->identityCreatedAt),
            'identity_status' => $this->identityStatus,
            'dkim_status' => $this->dkimStatus,
            'mail_from_domain' => $this->mailFromDomain,
            'mail_from_status' => $this->mailFromStatus,
            'records' => array_map(static fn (DnsRecord $r): array => $r->toApi(), $records),
            'verified_at' => Time::api($this->verifiedAt),
            'last_checked_at' => Time::api($this->lastCheckedAt),
            'last_error' => $this->lastError,
            'version' => $this->version,
            'created_at' => Time::api($this->createdAt),
            'created_by' => $this->createdByLabel,
            'updated_at' => Time::api($this->updatedAt),
            'deleted_at' => Time::api($this->deletedAt),
            'deleted_by' => $this->deletedByLabel,
        ];
    }
}
