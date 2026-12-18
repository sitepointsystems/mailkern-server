<?php

declare(strict_types=1);

namespace Mailkern\Testing;

/**
 * The Go part of the pre-push hook (M0 slice 4; docs/MAILSERVER.md, section 7): fast checks only, on the Go
 * packages a push changes, and never a block on something it could not check.
 *
 * - Go not installed: "Go checks skipped: go not installed", and the push goes.
 * - Nothing to compare with (no origin/develop), or no Go file changed since it: the push goes.
 * - Otherwise `gofmt -l` on the changed Go files and `go vet` on their packages. A file or package that fails
 *   blocks the push, unless it failed in the same way on origin/develop already: that is reported and the push
 *   goes, so nobody is blocked by a failure they did not cause.
 *
 * Every command goes through $run (command, working folder) => [exit code, output]; an exit code of -1 means the
 * program could not be started. bin/pre-push gives it proc_open; the tests give it a fake.
 */
final class PrePushGoCheck
{
    public const string SKIPPED_NO_GO = 'Go checks skipped: go not installed';
    public const string BASE = 'origin/develop';
    private const string MODULE = 'mailserver';

    /** @var \Closure(list<string>, string): array{0: int, 1: string} */
    private \Closure $run;

    /** @param callable(list<string>, string): array{0: int, 1: string} $run */
    public function __construct(private string $root, callable $run, private string $tmp)
    {
        $this->run = \Closure::fromCallable($run);
    }

    /** @return array{0: int, 1: list<string>} the hook's exit code (0 lets the push go) and what it prints */
    public function check(): array
    {
        [$code] = ($this->run)(['go', 'version'], $this->root);
        if ($code !== 0) {
            return [0, [self::SKIPPED_NO_GO]];
        }
        [$code, $base] = ($this->run)(['git', 'merge-base', self::BASE, 'HEAD'], $this->root);
        $base = trim($base);
        if ($code !== 0 || preg_match('/^[0-9a-f]{40,64}$/', $base) !== 1) {
            return [0, ['Go checks skipped: ' . self::BASE . ' not found, so there is nothing to compare with']];
        }
        [$code, $diff] = ($this->run)(['git', 'diff', '--name-only', '--diff-filter=ACMR', $base, 'HEAD', '--', self::MODULE], $this->root);
        if ($code !== 0) {
            return [0, ['Go checks skipped: git diff failed']];
        }
        $files = [];
        foreach (preg_split('/\R/', trim($diff)) ?: [] as $f) {
            $f = str_replace('\\', '/', trim($f));
            if (str_ends_with($f, '.go') && is_file($this->root . '/' . $f)) {
                $files[] = $f;
            }
        }
        if ($files === []) {
            return [0, ['Go checks: no Go file changed since ' . self::BASE]];
        }
        $packages = [];
        foreach ($files as $f) {
            $dir = dirname(substr($f, strlen(self::MODULE) + 1));
            $packages[$dir === '.' ? '.' : './' . $dir] = true;
        }
        $packages = array_keys($packages);
        sort($packages);

        $lines = ['Go checks on ' . count($packages) . ' changed package(s): ' . implode(', ', $packages)];
        $blocked = false;

        // gofmt: the changed files only.
        [$code, $out] = ($this->run)(array_merge(['gofmt', '-l'], $files), $this->root);
        $unformatted = [];
        if ($code === -1) {
            $lines[] = 'gofmt skipped: gofmt not installed';
        } else {
            $unformatted = array_values(array_filter(array_map(static fn (string $l): string => str_replace('\\', '/', trim($l)), preg_split('/\R/', trim($out)) ?: []), static fn (string $l): bool => $l !== ''));
            if ($code !== 0) {
                // gofmt -l prints a syntax error, not a file name: the file does not parse.
                $lines[] = 'gofmt: ' . trim($out);
                $unformatted = [];
                $blocked = true;
            }
        }
        foreach ($unformatted as $file) {
            if ($this->wasUnformattedOnBase($base, $file)) {
                $lines[] = "gofmt: $file is not formatted, as on " . self::BASE . ' already: not blocking';
            } else {
                $lines[] = "gofmt: $file is not formatted (run gofmt -w $file)";
                $blocked = true;
            }
        }

        // go vet: each changed package on its own, so a failure is attributed to its package.
        $baseTree = null;
        foreach ($packages as $package) {
            [$code, $out] = ($this->run)(['go', 'vet', $package], $this->root . '/' . self::MODULE);
            if ($code === 0) {
                continue;
            }
            $baseTree ??= $this->baseTree($base);
            $alreadyRed = $baseTree !== null && is_dir($baseTree . '/' . self::MODULE . '/' . ltrim(substr($package, 1), '/'))
                && ($this->run)(['go', 'vet', $package], $baseTree . '/' . self::MODULE)[0] !== 0;
            if ($alreadyRed) {
                $lines[] = "go vet $package fails, as on " . self::BASE . ' already: not blocking';
            } else {
                $lines[] = "go vet $package:";
                foreach (preg_split('/\R/', trim($out)) ?: [] as $l) {
                    $lines[] = '  ' . $l;
                }
                $blocked = true;
            }
        }

        if ($baseTree !== null) {
            self::remove($baseTree);
        }
        if ($blocked) {
            $lines[] = 'Push blocked by the Go checks above. Fix them and push again.';
            return [1, $lines];
        }
        $lines[] = 'Go checks passed.';
        return [0, $lines];
    }

    private function wasUnformattedOnBase(string $base, string $file): bool
    {
        [$code, $content] = ($this->run)(['git', 'show', $base . ':' . $file], $this->root);
        if ($code !== 0) {
            return false; // a new file: its formatting is this push's
        }
        $copy = $this->tmp . '/prepush-' . bin2hex(random_bytes(6)) . '.go';
        if (file_put_contents($copy, $content) === false) {
            return false;
        }
        try {
            [, $out] = ($this->run)(['gofmt', '-l', $copy], $this->root);
            return trim($out) !== '';
        } finally {
            @unlink($copy);
        }
    }

    /** Removes a folder this check made under its temporary folder, and nothing outside it. */
    private static function remove(string $dir): void
    {
        if (!is_dir($dir) || !str_contains(basename($dir), 'prepush-base-')) {
            return;
        }
        $items = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator($dir, \FilesystemIterator::SKIP_DOTS), \RecursiveIteratorIterator::CHILD_FIRST);
        foreach ($items as $item) {
            $item->isDir() && !$item->isLink() ? @rmdir($item->getPathname()) : @unlink($item->getPathname());
        }
        @rmdir($dir);
    }

    /** The module as it is on the base commit, unpacked into a folder of its own; null when that fails. */
    private function baseTree(string $base): ?string
    {
        $dir = $this->tmp . '/prepush-base-' . bin2hex(random_bytes(6));
        $tar = $dir . '.tar';
        [$code, $archive] = ($this->run)(['git', 'archive', '--format=tar', $base, self::MODULE], $this->root);
        if ($code !== 0 || $archive === '' || file_put_contents($tar, $archive) === false) {
            return null;
        }
        try {
            (new \PharData($tar))->extractTo($dir, null, true);
        } catch (\Throwable) {
            return null;
        } finally {
            @unlink($tar);
        }
        return $dir;
    }
}
