<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\Time;
use Mailkern\Tenants\Tenant;

/**
 * A mailbox as the resource shows it to people, keys and MCP (Mailbox is what mk-mail is told). Neither its password
 * hash nor its store id is ever part of it.
 */
final readonly class MailboxRecord
{
    /**
     * @param list<string> $protocols
     * @param list<string> $aliases
     */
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
        public array $protocols,
        public string $state,
        public int $sendLimitHour,
        public int $sendLimitDay,
        public ?string $sendingPausedAt,
        public ?string $sendingPausedReason,
        public string $passwordChangedAt,
        public int $version,
        public string $createdAt,
        public string $createdByLabel,
        public string $updatedAt,
        public ?string $deletedAt,
        public ?string $deletedByLabel,
        public array $aliases = [],
        /** The litigation hold on the mailbox (M8.3): when it was placed (null: none), why, by whom. */
        public ?string $holdAt = null,
        public ?string $holdReason = null,
        public ?string $holdByLabel = null,
        /** The level the hold was placed from (#969, LitigationHold::LEVEL_*); null: before #969, or no hold. */
        public ?int $holdByLevel = null,
        /** The outside address its mail is also sent to (#1754), as saved: whether its domain is allowed now is not said here. */
        public ?string $forwardTo = null,
    ) {
    }

    /** @param array<string, mixed> $row */
    public static function fromRow(array $row): self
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
            $row['protocols'] === '' ? [] : explode(',', (string) $row['protocols']),
            (string) $row['state'],
            (int) $row['send_limit_hour'],
            (int) $row['send_limit_day'],
            $row['sending_paused_at'] === null ? null : (string) $row['sending_paused_at'],
            $row['sending_paused_reason'] === null ? null : (string) $row['sending_paused_reason'],
            (string) $row['password_changed_at'],
            (int) $row['version'],
            (string) $row['created_at'],
            (string) $row['created_by_label'],
            (string) $row['updated_at'],
            $row['deleted_at'] === null ? null : (string) $row['deleted_at'],
            $row['deleted_by_label'] === null ? null : (string) $row['deleted_by_label'],
            ($row['aliases'] ?? null) === null || $row['aliases'] === '' ? [] : explode(',', (string) $row['aliases']),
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

    /**
     * @param ?list<string> $offered the protocols the mail server offers now (#1427 S4): another one in the row is not
     *                               answered; null answers them all
     * @return array<string, mixed>
     */
    public function toApi(string $tenantPublicId, ?array $offered = null): array
    {
        return [
            'id' => $this->publicId,
            'object' => 'mailbox',
            'tenant_id' => $tenantPublicId,
            'mail_domain_id' => $this->mailDomainPublicId,
            'address' => $this->address,
            'aliases' => $this->aliases,
            'quota' => ['bytes' => $this->quotaBytes, 'messages' => $this->quotaMessages],
            'forward_to' => $this->forwardTo,
            'protocols' => $offered === null ? $this->protocols : array_values(array_intersect($this->protocols, $offered)),
            'state' => $this->state,
            'send_limits' => ['per_hour' => $this->sendLimitHour, 'per_day' => $this->sendLimitDay],
            'sending_paused' => $this->sendingPausedAt !== null,
            'sending_paused_at' => Time::api($this->sendingPausedAt),
            'sending_paused_reason' => $this->sendingPausedReason,
            'litigation_hold' => Tenant::hold($this->holdAt, $this->holdReason, $this->holdByLabel, $this->holdByLevel),
            'password_changed_at' => Time::api($this->passwordChangedAt),
            'version' => $this->version,
            'created_at' => Time::api($this->createdAt),
            'created_by' => $this->createdByLabel,
            'updated_at' => Time::api($this->updatedAt),
            'deleted_at' => Time::api($this->deletedAt),
            'deleted_by' => $this->deletedByLabel,
        ];
    }
}
