<?php

declare(strict_types=1);

namespace Mailkern\Health;

/**
 * A file the worker and the scheduler touch on every loop, and that their health check reads. A file
 * rather than a Redis key: the check then needs no network, and a process that is stuck (not looping)
 * goes stale even when Redis is fine.
 */
final class Heartbeat
{
    public function __construct(private readonly string $path)
    {
    }

    public static function forRole(string $role): self
    {
        if (preg_match('/^[a-z]+$/', $role) !== 1) {
            throw new \InvalidArgumentException("Invalid heartbeat role '$role'.");
        }
        return new self(sys_get_temp_dir() . "/mailkern-$role.heartbeat");
    }

    public function beat(?int $at = null): void
    {
        $at ??= time();
        if (@file_put_contents($this->path, (string) $at) === false) {
            throw new \RuntimeException("Cannot write the heartbeat file {$this->path}.");
        }
    }

    /** Whether the last beat is at most $maxAgeSeconds old. */
    public function isFresh(int $maxAgeSeconds, ?int $now = null): bool
    {
        $now ??= time();
        $raw = @file_get_contents($this->path);
        if ($raw === false || preg_match('/^\d+$/', $raw) !== 1) {
            return false;
        }
        return $now - (int) $raw <= $maxAgeSeconds;
    }
}
