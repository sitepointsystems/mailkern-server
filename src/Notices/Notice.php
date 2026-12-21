<?php

declare(strict_types=1);

namespace Mailkern\Notices;

use Mailkern\Kernel\Time;

/**
 * Something Mailkern has to tell a tenant's owners (work item #304): shown in the app to the people who hold
 * notices:read in the tenant until one of them dismisses it, or until its cause is gone (resolved). The first
 * kind is a webhook endpoint that Mailkern disabled after its failure streak. Words and the subject's public id
 * only: never an endpoint's URL, which may hold a secret.
 *
 * States: open, dismissed (by a person, who is named), resolved (by Mailkern: the endpoint was resumed or deleted).
 * email_state: pending (the e-mail job has not run), sent (to the owners, through the tenant's own sending) or
 * skipped (email_note says why: no sending set up, no owner, the tenant may not send).
 */
final readonly class Notice
{
    public const string PREFIX = 'ntc';
    public const array KINDS = ['webhook_endpoint_disabled', self::STORAGE_HIGH, self::STORAGE_FULL];
    /** The tenant's mail storage at 90 % and at 100 % of its cap (#1550); their subject is the tenant. */
    public const string STORAGE_HIGH = 'mail_storage_high';
    public const string STORAGE_FULL = 'mail_storage_full';
    public const array STORAGE_KINDS = [self::STORAGE_HIGH, self::STORAGE_FULL];
    public const string SUBJECT_TENANT = 'tenant';
    public const array STATES = ['open', 'dismissed', 'resolved'];
    public const array EMAIL_STATES = ['pending', 'sent', 'skipped'];

    public function __construct(
        public int $id,
        public string $publicId,
        public int $tenantId,
        public string $kind,
        public string $subjectType,
        public string $subjectPublicId,
        public string $title,
        public string $body,
        public string $state,
        public string $emailState,
        public ?string $emailNote,
        public string $createdAt,
        public string $updatedAt,
        public ?string $closedAt,
        public ?string $closedByLabel,
    ) {
    }

    /** @param array<string, mixed> $row */
    public static function fromRow(array $row): self
    {
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['tenant_id'],
            (string) $row['kind'],
            (string) $row['subject_type'],
            (string) $row['subject_public_id'],
            (string) $row['title'],
            (string) $row['body'],
            (string) $row['state'],
            (string) $row['email_state'],
            $row['email_note'] === null ? null : (string) $row['email_note'],
            (string) $row['created_at'],
            (string) $row['updated_at'],
            $row['closed_at'] === null ? null : (string) $row['closed_at'],
            $row['closed_by_label'] === null ? null : (string) $row['closed_by_label'],
        );
    }

    public function isOpen(): bool
    {
        return $this->state === 'open';
    }

    /** @return array<string, mixed> */
    public function toApi(string $tenantPublicId): array
    {
        return [
            'id' => $this->publicId,
            'object' => 'notice',
            'tenant_id' => $tenantPublicId,
            'kind' => $this->kind,
            'subject' => ['type' => $this->subjectType, 'id' => $this->subjectPublicId],
            'title' => $this->title,
            'body' => $this->body,
            'state' => $this->state,
            'email' => ['state' => $this->emailState, 'note' => $this->emailNote],
            'created_at' => Time::api($this->createdAt),
            'updated_at' => Time::api($this->updatedAt),
            'closed_at' => Time::api($this->closedAt),
            'closed_by' => $this->closedByLabel,
        ];
    }
}
