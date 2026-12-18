<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use PHPUnit\Framework\TestCase;

/** The licence files and fields, the header on new source files and the list of third-party licences. */
final class LicenceTest extends TestCase
{
    private const string BASELINE = 'docs/licensing/files-before-the-header-rule.txt';

    public function testTheLicenceTextIsTheAgplAndItsReuseCopyIsTheSame(): void
    {
        $text = self::read('LICENSE');
        // The FSF's text, unmodified (https://www.gnu.org/licenses/agpl-3.0.txt).
        self::assertSame('0d96a4ff68ad6d4b6f1f30f713b18d5184912ba8dd389f86aa7710db079abcb0', hash('sha256', $text));
        self::assertSame($text, self::read('LICENSES/AGPL-3.0-only.txt'));
    }

    public function testTheManifestsAndReuseNameAgplOnly(): void
    {
        foreach (['composer.json', 'package.json'] as $file) {
            self::assertSame('AGPL-3.0-only', json_decode(self::read($file), true, 16, JSON_THROW_ON_ERROR)['license'] ?? null, $file);
        }
        $reuse = self::read('REUSE.toml');
        self::assertStringContainsString('SPDX-License-Identifier = "AGPL-3.0-only"', $reuse);
        self::assertStringContainsString('SitePoint Systems ApS', $reuse);
    }

    /**
     * Every source file written after the licence carries the SPDX header (CONTRIBUTING.md). Files that existed
     * before are listed in the baseline and covered by REUSE.toml; nothing is added to that list.
     */
    public function testEveryNewSourceFileCarriesTheSpdxHeader(): void
    {
        $root = dirname(__DIR__, 2);
        $before = array_flip(array_filter(explode("\n", self::read(self::BASELINE)), static fn (string $l): bool => $l !== '' && $l[0] !== '#'));
        $missing = [];
        $seen = 0;
        foreach (['bin', 'database', 'docker', 'mailserver', 'public', 'resources', 'src', 'templates', 'tests', 'webmail'] as $dir) {
            $files = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator("$root/$dir", \FilesystemIterator::SKIP_DOTS));
            foreach ($files as $file) {
                $path = str_replace('\\', '/', substr($file->getPathname(), strlen($root) + 1));
                // public/assets is built; bin holds scripts without an extension.
                if (!$file->isFile() || str_starts_with($path, 'public/assets/')
                    || ($dir !== 'bin' && preg_match('/\.(php|go|js|mjs|css|twig|sql|sh)$/', $path) !== 1)) {
                    continue;
                }
                $seen++;
                $head = (string) file_get_contents($file->getPathname(), false, null, 0, 1000);
                if (!isset($before[$path]) && !str_contains($head, 'SPDX-License-Identifier: AGPL-3.0-only')) {
                    $missing[] = $path;
                }
            }
        }
        self::assertGreaterThan(100, $seen);
        self::assertSame([], $missing, 'Add the two SPDX lines (CONTRIBUTING.md, "Licence header").');
    }

    public function testTheThirdPartyLicenceListIsCurrentAndFlagsNothing(): void
    {
        $process = proc_open([PHP_BINARY, dirname(__DIR__, 2) . '/bin/third-party-licenses', '--check'], [1 => ['pipe', 'w'], 2 => ['redirect', 1]], $pipes);
        self::assertIsResource($process);
        $output = (string) stream_get_contents($pipes[1]);
        fclose($pipes[1]);
        self::assertSame(0, proc_close($process), $output);
    }

    private static function read(string $file): string
    {
        $text = @file_get_contents(dirname(__DIR__, 2) . '/' . $file);
        self::assertIsString($text, "$file is missing");
        return str_replace("\r\n", "\n", $text);
    }
}
