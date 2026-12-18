<?php

declare(strict_types=1);

namespace Mailkern\Users;

use Mailkern\Kernel\Time;

/** A signed-in browser. Revoking it deletes the row: a revoked session can never come back. */
final readonly class Session
{
    public function __construct(
        public int $id,
        public string $publicId,
        public int $userId,
        public string $ip,
        public string $userAgent,
        public string $createdAt,
        public string $lastSeenAt,
        public string $expiresAt,
        /** A platform operator's view as this user (work item #334): the view_as row; null for the user's own sessions. */
        public ?int $viewAsId = null,
    ) {
    }

    /** @param array<string, mixed> $row */
    public static function fromRow(array $row): self
    {
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['user_id'],
            (string) $row['ip'],
            (string) $row['user_agent'],
            (string) $row['created_at'],
            (string) $row['last_seen_at'],
            (string) $row['expires_at'],
            isset($row['view_as_id']) ? (int) $row['view_as_id'] : null,
        );
    }

    /** @return array<string, mixed> */
    public function toApi(?int $currentSessionId = null): array
    {
        return [
            'id' => $this->publicId,
            'object' => 'session',
            'ip' => $this->ip,
            'user_agent' => $this->userAgent,
            'current' => $currentSessionId === $this->id,
            'created_at' => Time::api($this->createdAt),
            'last_seen_at' => Time::api($this->lastSeenAt),
            'expires_at' => Time::api($this->expiresAt),
        ];
    }
}
