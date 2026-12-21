<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\Time;

/** A domain a tenant receives mail for, with the number of its live mailboxes and its catch-all from the repository's join. */
final readonly class MailDomain
{
    public function __construct(
        public int $id,
        public string $publicId,
        public int $tenantId,
        public string $domain,
        public bool $inboundEnabled,
        public string $dnsStatus,
        public ?string $checkedAt,
        public int $liveMailboxes,
        public int $deletedMailboxes,
        public int $version,
        public string $createdAt,
        public string $createdByLabel,
        public string $updatedAt,
        public ?string $deletedAt,
        public ?string $deletedByLabel,
        /**
         * The catch-all (#1704): the public id and address of the mailbox that takes mail to unknown addresses in the
         * domain, or null. A deleted mailbox stays named while it can be restored; it receives nothing meanwhile.
         */
        public ?string $catchAllMailboxId = null,
        public ?string $catchAllAddress = null,
    ) {
    }

    /** @param array<string, mixed> $row */
    public static function fromRow(array $row): self
    {
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['tenant_id'],
            (string) $row['domain'],
            (bool) $row['inbound_enabled'],
            (string) ($row['dns_status'] ?? 'unchecked'),
            isset($row['checked_at']) ? (string) $row['checked_at'] : null,
            (int) ($row['live_mailboxes'] ?? 0),
            (int) ($row['deleted_mailboxes'] ?? 0),
            (int) $row['version'],
            (string) $row['created_at'],
            (string) $row['created_by_label'],
            (string) $row['updated_at'],
            $row['deleted_at'] === null ? null : (string) $row['deleted_at'],
            $row['deleted_by_label'] === null ? null : (string) $row['deleted_by_label'],
            isset($row['catch_all_public_id']) ? (string) $row['catch_all_public_id'] : null,
            isset($row['catch_all_address']) ? (string) $row['catch_all_address'] : null,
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
            'object' => 'mail_domain',
            'tenant_id' => $tenantPublicId,
            'domain' => $this->domain,
            'inbound_enabled' => $this->inboundEnabled,
            'catch_all' => $this->catchAllMailboxId === null ? null : ['mailbox_id' => $this->catchAllMailboxId, 'address' => (string) $this->catchAllAddress],
            'mailbox_count' => $this->liveMailboxes,
            'dns_status' => $this->dnsStatus,
            'checked_at' => Time::api($this->checkedAt),
            'version' => $this->version,
            'created_at' => Time::api($this->createdAt),
            'created_by' => $this->createdByLabel,
            'updated_at' => Time::api($this->updatedAt),
            'deleted_at' => Time::api($this->deletedAt),
            'deleted_by' => $this->deletedByLabel,
        ];
    }
}
