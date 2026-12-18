<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\Time;

/** An app password of a mailbox as the API shows it (M5.2): never the password, its hash or its selector. */
final readonly class MailboxAppPassword
{
    public function __construct(
        public int $id,
        public string $publicId,
        public string $mailboxPublicId,
        public string $name,
        public ?string $lastUsedAt,
        public string $createdAt,
        public string $createdByLabel,
    ) {
    }

    /** @param array<string, mixed> $row */
    public static function fromRow(array $row): self
    {
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (string) $row['mailbox_public_id'],
            (string) $row['name'],
            $row['last_used_at'] === null ? null : (string) $row['last_used_at'],
            (string) $row['created_at'],
            (string) $row['created_by_label'],
        );
    }

    /** @return array<string, mixed> */
    public function toApi(): array
    {
        return [
            'id' => $this->publicId,
            'object' => 'mailbox_app_password',
            'mailbox_id' => $this->mailboxPublicId,
            'name' => $this->name,
            'last_used_at' => Time::api($this->lastUsedAt),
            'created_at' => Time::api($this->createdAt),
            'created_by' => $this->createdByLabel,
        ];
    }
}
