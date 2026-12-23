<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\Time;
use Mailkern\Tenants\Tenant;

/**
 * A shared mailbox as the resource shows it (M8.2b): its address, its quota and its live members. It never logs in,
 * so it has no password, protocols or send limits; neither its store id nor its password hash is ever part of it.
 */
final readonly class SharedMailboxRecord
{
    /** @param list<string> $members the live members' addresses, sorted */
    public function __construct(
        public int $id,
        public string $publicId,
        public int $tenantId,
        public int $mailDomainId,
        public string $mailDomainPublicId,
        public ?string $mailDomainDeletedAt,
        public string $address,
        public ?int $quotaBytes,
        public ?int $quotaMessages,
        public array $members,
        public int $version,
        public string $createdAt,
        public string $createdByLabel,
        public string $updatedAt,
        public ?string $deletedAt,
        public ?string $deletedByLabel,
        /** The litigation hold on the shared mailbox (M8.3): when it was placed (null: none), why, by whom. */
        public ?string $holdAt = null,
        public ?string $holdReason = null,
        public ?string $holdByLabel = null,
        /** The level the hold was placed from (#969, LitigationHold::LEVEL_*); null: before #969, or no hold. */
        public ?int $holdByLevel = null,
        /** The outside address its mail is also sent to (#1754), as saved: whether its domain is allowed now is not said here. */
        public ?string $forwardTo = null,
    ) {
    }

    /**
     * @param array<string, mixed> $row
     * @param list<string> $members
     */
    public static function fromRow(array $row, array $members): self
    {
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['tenant_id'],
            (int) $row['mail_domain_id'],
            (string) $row['mail_domain_public_id'],
            $row['mail_domain_deleted_at'] === null ? null : (string) $row['mail_domain_deleted_at'],
            (string) $row['address'],
            $row['quota_bytes'] === null ? null : (int) $row['quota_bytes'],
            $row['quota_messages'] === null ? null : (int) $row['quota_messages'],
            $members,
            (int) $row['version'],
            (string) $row['created_at'],
            (string) $row['created_by_label'],
            (string) $row['updated_at'],
            $row['deleted_at'] === null ? null : (string) $row['deleted_at'],
            $row['deleted_by_label'] === null ? null : (string) $row['deleted_by_label'],
            isset($row['hold_at']) ? (string) $row['hold_at'] : null,
            isset($row['hold_reason']) ? (string) $row['hold_reason'] : null,
            isset($row['hold_by_label']) ? (string) $row['hold_by_label'] : null,
            isset($row['hold_by_level']) ? (int) $row['hold_by_level'] : null,
            isset($row['forward_to']) ? (string) $row['forward_to'] : null,
        );
    }

    public function isDeleted(): bool
    {
        return $this->deletedAt !== null;
    }

    /** @return array<string, mixed> */
    public function toApi(string $tenantPublicId): array
    {
        return [
            'id' => $this->publicId,
            'object' => 'shared_mailbox',
            'tenant_id' => $tenantPublicId,
            'mail_domain_id' => $this->mailDomainPublicId,
            'address' => $this->address,
            'members' => $this->members,
            'member_count' => count($this->members),
            'quota' => ['bytes' => $this->quotaBytes, 'messages' => $this->quotaMessages],
            'forward_to' => $this->forwardTo,
            'litigation_hold' => Tenant::hold($this->holdAt, $this->holdReason, $this->holdByLabel, $this->holdByLevel),
            'version' => $this->version,
            'created_at' => Time::api($this->createdAt),
            'created_by' => $this->createdByLabel,
            'updated_at' => Time::api($this->updatedAt),
            'deleted_at' => Time::api($this->deletedAt),
            'deleted_by' => $this->deletedByLabel,
        ];
    }
}
