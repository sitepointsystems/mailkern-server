<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Kernel;

/**
 * A new file that takes a secret (a password) instead of stdout, for the operator commands' --secret-file option
 * (work item #1434 B0): an agent's or a terminal's transcript is a log, and a secret does not belong in one.
 *
 * The file is made before anything else happens, so a bad path is refused before an account or a mailbox exists.
 * It must not exist yet: an existing file, folder or link is refused and never overwritten or followed, and so is a
 * path whose folder does not exist. It is opened with mode "x" under umask 077 and then set to 0600, so only the
 * owner can read it. A run that fails calls discard(), which removes the file this run made and nothing else.
 */
final class SecretFile
{
    /** @var resource|null */
    private $handle;

    /** @param resource $handle */
    private function __construct(public readonly string $path, $handle)
    {
        $this->handle = $handle;
    }

    /** @throws \RuntimeException when the path exists, its folder does not, or the file cannot be made. */
    public static function create(string $path): self
    {
        if ($path === '' || str_contains($path, "\0")) {
            throw new \RuntimeException('--secret-file needs a path.');
        }
        if (file_exists($path) || is_link($path)) {
            throw new \RuntimeException("--secret-file $path exists already; give a path that does not exist (nothing was overwritten).");
        }
        $folder = dirname($path);
        if (!is_dir($folder)) {
            throw new \RuntimeException("--secret-file $path: the folder $folder does not exist.");
        }
        $old = umask(0077);
        try {
            $handle = @fopen($path, 'x');
        } finally {
            umask($old);
        }
        if ($handle === false) {
            throw new \RuntimeException("--secret-file $path could not be made (it exists, or the folder is not writable).");
        }
        if (!@chmod($path, 0600) && DIRECTORY_SEPARATOR === '/') {
            fclose($handle);
            @unlink($path);
            throw new \RuntimeException("--secret-file $path: its mode could not be set to 0600, so it was removed.");
        }
        return new self($path, $handle);
    }

    public function write(string $text): void
    {
        if ($this->handle === null) {
            throw new \LogicException('The secret file is closed.');
        }
        if (fwrite($this->handle, $text) !== strlen($text) || !fflush($this->handle)) {
            throw new \RuntimeException("--secret-file {$this->path} could not be written.");
        }
    }

    public function close(): void
    {
        if ($this->handle !== null) {
            fclose($this->handle);
            $this->handle = null;
        }
    }

    /** Closes and removes the file this run made, after a failure. */
    public function discard(): void
    {
        $this->close();
        @unlink($this->path);
    }
}
