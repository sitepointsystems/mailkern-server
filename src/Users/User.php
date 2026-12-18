<?php

declare(strict_types=1);

namespace Mailkern\Users;

use Mailkern\Kernel\Time;

/** A person who signs in to the admin UI. The password hash never leaves this class's row. */
final readonly class User
{
    public const array THEMES = ['system', 'light', 'dark'];
    /** The start of a password hash that is no hash: see unusablePasswordHash(). */
    public const string UNSET_PASSWORD = '!unset:';

    public function __construct(
        public int $id,
        public string $publicId,
        public string $email,
        public string $name,
        public string $passwordHash,
        public bool $operator,
        public string $theme,
        public ?string $lastSignInAt,
        public int $version,
        public string $createdAt,
        public string $createdByLabel,
        public string $updatedAt,
        public ?string $deletedAt,
        public ?string $deletedByLabel,
        /** Set while the account signs in with an initial password: it must choose its own first. */
        public bool $mustChangePassword = false,
    ) {
    }

    /** @param array<string, mixed> $row */
    public static function fromRow(array $row): self
    {
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (string) $row['email'],
            (string) $row['name'],
            (string) $row['password_hash'],
            (bool) $row['is_operator'],
            (string) $row['theme'],
            $row['last_sign_in_at'] === null ? null : (string) $row['last_sign_in_at'],
            (int) $row['version'],
            (string) $row['created_at'],
            (string) $row['created_by_label'],
            (string) $row['updated_at'],
            $row['deleted_at'] === null ? null : (string) $row['deleted_at'],
            $row['deleted_by_label'] === null ? null : (string) $row['deleted_by_label'],
            (bool) ($row['must_change_password'] ?? false),
        );
    }

    public function isDeleted(): bool
    {
        return $this->deletedAt !== null;
    }

    /**
     * A password hash that no password_verify() ever matches, because it is not a hash at all. Accounts
     * that "Add member" created before initial passwords (PR 10) carry one until their set-password link
     * is used or "New initial password" replaces it.
     */
    public static function unusablePasswordHash(): string
    {
        return self::UNSET_PASSWORD . bin2hex(random_bytes(16));
    }

    /** Whether the account has a password it can sign in with. */
    public function hasPassword(): bool
    {
        return !str_starts_with($this->passwordHash, self::UNSET_PASSWORD);
    }

    /**
     * Invited and not yet taken over: the person has not chosen a password of their own. That is an
     * account still on its initial password (must_change_password), or one from before initial passwords
     * with no password and no sign-in. Only such an account can get a new initial password from a tenant,
     * so nobody takes over an account whose owner has chosen a password.
     */
    public function awaitingOwnPassword(): bool
    {
        return $this->mustChangePassword || (!$this->hasPassword() && $this->lastSignInAt === null);
    }

    /** @return array<string, mixed> */
    public function toApi(): array
    {
        return [
            'id' => $this->publicId,
            'object' => 'user',
            'email' => $this->email,
            'name' => $this->name,
            'is_operator' => $this->operator,
            'theme' => $this->theme,
            'last_sign_in_at' => Time::api($this->lastSignInAt),
            'must_change_password' => $this->mustChangePassword,
            'version' => $this->version,
            'created_at' => Time::api($this->createdAt),
            'created_by' => $this->createdByLabel,
            'updated_at' => Time::api($this->updatedAt),
            'deleted_at' => Time::api($this->deletedAt),
            'deleted_by' => $this->deletedByLabel,
        ];
    }
}
