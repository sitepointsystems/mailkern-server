<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/**
 * Reads the Mailkern API key from a file, never from the command line or the environment. On a system with POSIX
 * permissions a file that others may read is refused. Every error names the path and the problem, never the
 * file's content.
 */
final class KeyFile
{
    public const string DEFAULT_PATH = '~/.config/mailkern/api-key';

    /** An API key as Mailkern issues it: mk_ and 48 hexadecimal digits. */
    private const string FORMAT = '/^mk_[0-9a-f]{48}$/';

    /**
     * @param string|null $home the home directory for a leading ~ (default: HOME, or USERPROFILE on Windows)
     * @param bool|null $posix whether to check permissions (default: on every system but Windows)
     */
    public static function read(string $path, ?string $home = null, ?bool $posix = null): ApiKeySecret
    {
        $resolved = self::resolve($path, $home);
        clearstatcache(true, $resolved);
        if (!is_file($resolved)) {
            throw new LiveCheckError("The key file $resolved does not exist. Put the API key in it (one line), or name another file with --key-file.");
        }
        $posix ??= DIRECTORY_SEPARATOR === '/';
        if ($posix) {
            $mode = fileperms($resolved);
            if ($mode !== false && ($mode & 0o004) !== 0) {
                throw new LiveCheckError(sprintf('The key file %s can be read by every user on this system (mode %o). Run: chmod 600 %s', $resolved, $mode & 0o777, $resolved));
            }
        }
        $raw = @file_get_contents($resolved);
        if ($raw === false) {
            throw new LiveCheckError("The key file $resolved cannot be read by this user.");
        }
        $key = trim($raw);
        if ($key === '') {
            throw new LiveCheckError("The key file $resolved is empty.");
        }
        if (preg_match(self::FORMAT, $key) !== 1) {
            throw new LiveCheckError("The key file $resolved does not hold one Mailkern API key (mk_ and 48 hexadecimal digits, on one line, nothing else). Its content is not shown.");
        }

        return new ApiKeySecret($key);
    }

    public static function resolve(string $path, ?string $home = null): string
    {
        if ($path !== '~' && !str_starts_with($path, '~/') && !str_starts_with($path, '~\\')) {
            return $path;
        }
        $home ??= self::home();
        if ($home === '') {
            throw new LiveCheckError("The key file path $path starts with ~, but this system names no home directory. Give the full path with --key-file.");
        }

        return rtrim($home, '/\\') . substr($path, 1);
    }

    private static function home(): string
    {
        foreach (['HOME', 'USERPROFILE'] as $name) {
            $value = getenv($name);
            if (is_string($value) && $value !== '') {
                return $value;
            }
        }

        return '';
    }
}
