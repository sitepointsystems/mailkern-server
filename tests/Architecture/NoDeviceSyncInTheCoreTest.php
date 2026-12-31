<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use PHPUnit\Framework\TestCase;

/**
 * The guard over the whole repository (#1491, #1427 S5, #2873): the core and the control plane know no extension by
 * name, so a build can leave the device sync extension out. The mail server's module has a guard of its own
 * (mailserver/extensions/guard_test.go); this one reads every other file too: the control plane, templates, the API's
 * spec, docs, tests, fixtures, compose and the web client. Every file is read, whatever its kind, and its path is
 * checked as well, except the places in unguarded().
 *
 * The words are put together here so this file does not hold them itself.
 */
final class NoDeviceSyncInTheCoreTest extends TestCase
{
    /** @return list<string> */
    private static function guarded(): array
    {
        return [
            'active' . 'sync',
            'wb' . 'xml',
            'air' . 'sync',
            'folder' . 'hierarchy',
            'mobile' . 'sync',
            'com.apple.' . 'eas',
            'microsoft-server-' . 'active' . 'sync',
        ];
    }

    /**
     * The folders that are not the repository's own files (dependencies, build output, the local scratch folder), and
     * what may name the extension: its own folder, the main package that builds it in, the texts that carry its patent
     * warning and say how to turn it on, and the test of that warning.
     *
     * @return list<string>
     */
    private static function unguarded(): array
    {
        return [
            '.git/',
            'vendor/',
            'node_modules/',
            'var/',
            'public/build/',
            'public/assets/',
            'mailserver/extensions/' . 'active' . 'sync/',
            'mailserver/cmd/mk-mail/main.go',
            'README.md',
            'LICENSING.md',
            'THIRD-PARTY-LICENSES.md',
            'bin/third-party-licenses',
            'docs/OPERATIONS.md',
            'docs/PROGRESS.md',
            'tests/Architecture/' . 'Active' . 'SyncNoticeTest.php',
        ];
    }

    public function testTheRepositoryHoldsNoDeviceSyncOutsideTheExtension(): void
    {
        $found = self::findings(dirname(__DIR__, 2), self::unguarded());
        self::assertSame([], $found, "The core holds what belongs to the extension:\n" . implode("\n", $found));
    }

    /**
     * The guard bites: a planted route, a code page table, a fixture of the binary format, a doc and a copy of the
     * extension's folder elsewhere are each found; the extension's own folder and a dependency's are not read.
     */
    public function testTheGuardFindsWhatIsPlanted(): void
    {
        $root = sys_get_temp_dir() . '/mk-guard-' . bin2hex(random_bytes(6));
        $write = static function (string $rel, string $body) use ($root): void {
            $path = "$root/$rel";
            if (!is_dir(dirname($path))) {
                mkdir(dirname($path), 0o755, true);
            }
            file_put_contents($path, $body);
        };
        try {
            $write('src/Planted.php', "<?php\nconst PATH = '/Microsoft-Server-" . 'Active' . "Sync';\n");
            $write('templates/codepages.twig', '{{ "Air' . 'Sync" }} {{ "Folder' . 'Hierarchy" }}');
            $write('tests/Fixtures/sync.wb' . 'xml', "\x03\x01\x6a\x00");
            $write('docs/notes.md', 'The WB' . "XML parser.\n");
            $write('fine/fine.php', "<?php\n");
            $write('mailserver/extensions/' . 'active' . 'sync/handler.go', 'const p = "/Microsoft-Server-' . 'Active' . 'Sync"');
            $write('mailserver/internal/' . 'active' . 'sync/handler.go', 'const p = "/Microsoft-Server-' . 'Active' . 'Sync"');
            $write('vendor/some/lib.php', 'mobile' . 'sync');
            $g = self::guarded();
            $want = [
                'docs/notes.md: ' . $g[1],
                'mailserver/internal/' . 'active' . 'sync/handler.go: ' . $g[0],
                'mailserver/internal/' . 'active' . 'sync/handler.go: ' . $g[6],
                'mailserver/internal/' . 'active' . 'sync/handler.go: the name holds ' . $g[0],
                'src/Planted.php: ' . $g[0],
                'src/Planted.php: ' . $g[6],
                'templates/codepages.twig: ' . $g[2],
                'templates/codepages.twig: ' . $g[3],
                'tests/Fixtures/sync.wb' . 'xml: the name holds ' . $g[1],
            ];
            sort($want);
            self::assertSame($want, self::findings($root, self::unguarded()));
        } finally {
            $files = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator($root, \FilesystemIterator::SKIP_DOTS), \RecursiveIteratorIterator::CHILD_FIRST);
            foreach ($files as $f) {
                $f->isDir() ? rmdir($f->getPathname()) : unlink($f->getPathname());
            }
            rmdir($root);
        }
    }

    /**
     * Every file under $root that holds a guarded word (in any case), or whose path does, as "path: word", sorted.
     *
     * @param list<string> $skip
     * @return list<string>
     */
    private static function findings(string $root, array $skip): array
    {
        $out = [];
        $walk = static function (string $dir) use (&$walk, &$out, $root, $skip): void {
            foreach (scandir($dir) ?: [] as $name) {
                if ($name === '.' || $name === '..') {
                    continue;
                }
                $path = "$dir/$name";
                $rel = substr($path, strlen($root) + 1);
                if (is_dir($path) && !is_link($path)) {
                    if (!in_array("$rel/", $skip, true)) {
                        $walk($path);
                    }
                    continue;
                }
                if (in_array($rel, $skip, true) || !is_file($path)) {
                    continue;
                }
                $lower = strtolower((string) file_get_contents($path));
                foreach (self::guarded() as $w) {
                    if (str_contains($lower, $w)) {
                        $out[] = "$rel: $w";
                    }
                }
                foreach (self::guarded() as $w) {
                    if (str_contains(strtolower($rel), $w)) {
                        $out[] = "$rel: the name holds $w";
                    }
                }
            }
        };
        $walk($root);
        sort($out);

        return $out;
    }
}
