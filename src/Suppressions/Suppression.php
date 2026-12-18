<?php

declare(strict_types=1);

namespace Mailkern\Suppressions;

use Mailkern\Kernel\Time;

/**
 * An address of a tenant that must not receive mail. The address arrives here decrypted by the repository;
 * the row itself holds only its lookup hash and its ciphertext. It is null when the ciphertext cannot be
 * read (APP_KEY changed): the suppression still holds, through the hash, but the address cannot be shown.
 *
 * Reasons, strongest first. When an address is suppressed again for a stronger reason (a complaint after a
 * hard bounce), the stronger one replaces the weaker; a weaker one never replaces a stronger one.
 * - complained: the recipient marked a message as spam (feedback, slice 8).
 * - hard_bounced: the address does not exist or refuses mail for good (feedback, slice 8).
 * - soft_bounced: the address kept bouncing temporarily, on the days the tenant's soft bounce rule names, with no
 *   delivery in between (feedback, #291).
 * - invalid: the address is known to be wrong.
 * - unsubscribed: the recipient asked for no more mail, and the tenant records it here.
 * - manual: someone suppressed it, for a reason in the note.
 *
 * Sources: manual (the create operation: a person, a key or an agent), import (a CSV import), feedback
 * (SES bounces and complaints, slice 8). The source is set by Mailkern, never by the caller.
 */
final readonly class Suppression
{
    public const array REASONS = ['complained', 'hard_bounced', 'soft_bounced', 'invalid', 'unsubscribed', 'manual'];
    public const array SOURCES = ['manual', 'import', 'feedback'];

    public const array REASON_LABELS = [
        'complained' => 'Complained',
        'hard_bounced' => 'Hard bounce',
        'soft_bounced' => 'Repeated soft bounces',
        'invalid' => 'Invalid address',
        'unsubscribed' => 'Unsubscribed',
        'manual' => 'Manual',
    ];

    public const array SOURCE_LABELS = ['manual' => 'Added by hand', 'import' => 'Imported', 'feedback' => 'SES feedback'];

    public function __construct(
        public int $id,
        public string $publicId,
        public int $tenantId,
        public string $emailHash,
        public ?string $email,
        public string $reason,
        public string $source,
        public string $note,
        public int $version,
        public string $createdAt,
        public string $createdByLabel,
        public string $updatedAt,
        public ?string $deletedAt,
        public ?string $deletedByLabel,
    ) {
    }

    /** @param array<string, mixed> $row */
    public static function fromRow(array $row, ?string $email): self
    {
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['tenant_id'],
            (string) $row['email_hash'],
            $email,
            (string) $row['reason'],
            (string) $row['source'],
            (string) $row['note'],
            (int) $row['version'],
            (string) $row['created_at'],
            (string) $row['created_by_label'],
            (string) $row['updated_at'],
            $row['deleted_at'] === null ? null : (string) $row['deleted_at'],
            $row['deleted_by_label'] === null ? null : (string) $row['deleted_by_label'],
        );
    }

    /** Whether $reason outranks $than (REASONS is strongest first). */
    public static function stronger(string $reason, string $than): bool
    {
        $rank = array_flip(self::REASONS);
        return ($rank[$reason] ?? PHP_INT_MAX) < ($rank[$than] ?? PHP_INT_MAX);
    }

    public function isDeleted(): bool
    {
        return $this->deletedAt !== null;
    }

    /** The name a person types to confirm a permanent delete: the address, or the id when it cannot be read. */
    public function name(): string
    {
        return $this->email ?? $this->publicId;
    }

    /** @return array<string, mixed> */
    public function toApi(string $tenantPublicId): array
    {
        return [
            'id' => $this->publicId,
            'object' => 'suppression',
            'tenant_id' => $tenantPublicId,
            'email' => $this->email,
            'reason' => $this->reason,
            'source' => $this->source,
            'note' => $this->note,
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
