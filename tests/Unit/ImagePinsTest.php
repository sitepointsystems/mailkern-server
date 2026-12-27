<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Testing\ImagePins;
use PHPUnit\Framework\TestCase;
use RuntimeException;

/** The image and action pins (PKG-1), with the registries' answers scripted: no test asks one. */
final class ImagePinsTest extends TestCase
{
    private string $root;

    protected function setUp(): void
    {
        $this->root = sys_get_temp_dir() . '/mailkern-pins-' . bin2hex(random_bytes(4));
        mkdir($this->root . '/.github/workflows', 0o777, true);
    }

    protected function tearDown(): void
    {
        array_map(unlink(...), [...glob($this->root . '/.github/workflows/*') ?: [], ...glob($this->root . '/*') ?: []]);
        rmdir($this->root . '/.github/workflows');
        rmdir($this->root . '/.github');
        rmdir($this->root);
    }

    public function testEveryImageAndActionWithoutAPinIsAProblem(): void
    {
        $this->file('Dockerfile', "FROM example/base:1 AS build\nFROM build AS test\nFROM scratch\n"
            . "COPY --from=build /a /a\nCOPY --from=example/tool:2 /b /b\nRUN --mount=type=bind,from=example/mount:3 true\n");
        $this->file('compose.yml', "services:\n  db:\n    image: example/db:4\n  cache: { image: example/cache:5 }\n");
        $this->file('.github/workflows/ci.yml', "jobs:\n  a:\n    container: example/job:6\n    steps:\n"
            . "      - uses: example/repo@v4\n      - uses: docker://example/step:7\n      - uses: ./local\n");

        self::assertSame([
            '.github/workflows/ci.yml:3: example/job:6 is not pinned',
            '.github/workflows/ci.yml:5: example/repo is not pinned',
            '.github/workflows/ci.yml:6: example/step:7 is not pinned',
            'Dockerfile:1: example/base:1 is not pinned',
            'Dockerfile:5: example/tool:2 is not pinned',
            'Dockerfile:6: example/mount:3 is not pinned',
            'compose.yml:3: example/db:4 is not pinned',
            'compose.yml:4: example/cache:5 is not pinned',
        ], ImagePins::problems($this->root));
    }

    public function testPinnedFilesThatAgreeHaveNoProblem(): void
    {
        $this->pinnedFiles(self::digest('a'), self::digest('a'));

        self::assertSame([], ImagePins::problems($this->root));
    }

    public function testAnotherPinForTheSameImageInTwoFilesIsAProblem(): void
    {
        $this->pinnedFiles(self::digest('a'), self::digest('b'));

        self::assertSame(['docker-compose.yml:3: example/db:4 has another pin than compose.local.yml:3: example/db:4'], ImagePins::problems($this->root));
    }

    public function testAPinThatNamesNoTagIsAProblem(): void
    {
        $this->file('Dockerfile', 'FROM example/base@' . self::digest('a') . "\n");
        $this->file('.github/workflows/ci.yml', '      - uses: example/repo@' . str_repeat('c', 40) . "\n");

        self::assertCount(2, ImagePins::problems($this->root));
    }

    public function testLookingSaysWhatIsBehindAndChangesNothing(): void
    {
        $this->pinnedFiles(self::digest('a'), self::digest('a'));
        $before = $this->contents();

        [$code, $lines] = ImagePins::run($this->root, self::registry(self::digest('b'), str_repeat('c', 40)));

        self::assertSame(1, $code);
        self::assertSame('MAILKERN-PINS: behind=2 moved=0 unpinned=0 unknown=0', end($lines));
        self::assertSame($before, $this->contents());
    }

    public function testMovingChangesOnlyTheDigestAndTheCommit(): void
    {
        $this->pinnedFiles(self::digest('a'), self::digest('a'));
        $before = $this->contents();

        [$code] = ImagePins::run($this->root, self::registry(self::digest('b'), str_repeat('d', 40)), true);

        self::assertSame(0, $code);
        self::assertSame(str_replace([self::digest('a'), str_repeat('c', 40)], [self::digest('b'), str_repeat('d', 40)], $before), $this->contents());
    }

    public function testMovingOneNameLeavesTheOthers(): void
    {
        $this->pinnedFiles(self::digest('a'), self::digest('a'));

        ImagePins::run($this->root, self::registry(self::digest('b'), str_repeat('d', 40)), true, ['example/db:4']);

        self::assertStringContainsString(self::digest('b'), $this->contents());
        self::assertStringContainsString(str_repeat('c', 40), $this->contents());
        self::assertSame(2, ImagePins::run($this->root, self::registry(self::digest('b'), ''), true, ['example/none:1'])[0]);
    }

    public function testARegistryThatDoesNotAnswerNeverCountsAsCurrent(): void
    {
        $this->pinnedFiles(self::digest('a'), self::digest('a'));
        $before = $this->contents();
        $silent = static fn (): string => throw new RuntimeException('no answer');

        foreach ([$silent, static fn (): string => 'not a digest'] as $registry) {
            [$code, $lines] = ImagePins::run($this->root, $registry, true);
            self::assertSame(2, $code);
            self::assertSame('MAILKERN-PINS: behind=0 moved=0 unpinned=0 unknown=3', end($lines));
        }
        self::assertSame($before, $this->contents());
    }

    private function pinnedFiles(string $local, string $production): void
    {
        $this->file('compose.local.yml', "services:\n  db:\n    image: example/db:4@$local\n");
        $this->file('docker-compose.yml', "services:\r\n  db:\r\n    image: example/db:4@$production\r\n");
        $this->file('.github/workflows/ci.yml', '      - uses: example/repo@' . str_repeat('c', 40) . " # v4\n");
    }

    /** @return callable(string): string */
    private static function registry(string $digest, string $commit): callable
    {
        return static fn (string $kind): string => $kind === 'image' ? $digest : $commit;
    }

    private static function digest(string $character): string
    {
        return 'sha256:' . str_repeat($character, 64);
    }

    private function file(string $path, string $content): void
    {
        file_put_contents("$this->root/$path", $content);
    }

    private function contents(): string
    {
        return implode('', array_map(
            fn (string $path): string => (string) file_get_contents("$this->root/$path"),
            ['.github/workflows/ci.yml', 'compose.local.yml', 'docker-compose.yml'],
        ));
    }
}
