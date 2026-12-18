<?php

declare(strict_types=1);

namespace Mailkern\Memberships;

use Mailkern\Kernel\Time;
use Mailkern\Tenancy\Role;

/** A person's membership of a tenant, with their role there. Read together with the user's e-mail and name. */
final readonly class Membership
{
    public function __construct(
        public int $id,
        public string $publicId,
        public int $tenantId,
        public int $userId,
        public string $userPublicId,
        public string $email,
        public string $userName,
        public bool $userActive,
        public bool $userInvited,
        public string $role,
        public int $version,
        public string $createdAt,
        public string $createdByLabel,
        public string $updatedAt,
        public ?string $deletedAt,
        public ?string $deletedByLabel,
    ) {
    }

    /** @param array<string, mixed> $row a memberships row joined with user_public_id, user_email, user_name, user_deleted_at */
    public static function fromRow(array $row): self
    {
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['tenant_id'],
            (int) $row['user_id'],
            (string) $row['user_public_id'],
            (string) $row['user_email'],
            (string) $row['user_name'],
            $row['user_deleted_at'] === null,
            (bool) ($row['user_invited'] ?? false),
            (string) $row['role'],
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

    /** @return array<string, mixed> */
    public function toApi(string $tenantPublicId): array
    {
        return [
            'id' => $this->publicId,
            'object' => 'membership',
            'tenant_id' => $tenantPublicId,
            'user_id' => $this->userPublicId,
            'email' => $this->email,
            'name' => $this->userName,
            'user_active' => $this->userActive,
            'invited' => $this->userInvited,
            'role' => $this->role,
            'scopes' => Role::scopes($this->role),
            'version' => $this->version,
            'created_at' => Time::api($this->createdAt),
            'created_by' => $this->createdByLabel,
            'updated_at' => Time::api($this->updatedAt),
            'deleted_at' => Time::api($this->deletedAt),
            'deleted_by' => $this->deletedByLabel,
        ];
    }
}
