<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Testing\PrePushGoCheck;
use PHPUnit\Framework\TestCase;

/**
 * The Go checks of the pre-push hook (M0 slice 4). Git, go and gofmt are replaced by a fake that answers from the
 * test's script and records every command, so each behaviour is tested without Go: the test container has none,
 * like many laptops. The real run without Go is Integration\PrePushHookTest.
 */
final class PrePushGoCheckTest extends TestCase
{
    private const string BASE = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';

    private string $root;
    private string $tmp;
    /** @var list<array{0: list<string>, 1: string}> */
    private array $ran = [];

    protected function setUp(): void
    {
        $this->root = sys_get_temp_dir() . '/mailkern-prepush-' . bin2hex(random_bytes(4));
        $this->tmp = $this->root . '-tmp';
        mkdir($this->root . '/mailserver/internal/health', 0o777, true);
        mkdir($this->root . '/mailserver/cmd/mk-mail', 0o777, true);
        mkdir($this->tmp);
        file_put_contents($this->root . '/mailserver/internal/health/health.go', "package health\n");
        file_put_contents($this->root . '/mailserver/cmd/mk-mail/main.go', "package main\n");
    }

    protected function tearDown(): void
    {
        foreach ([$this->root, $this->tmp] as $dir) {
            if (!is_dir($dir)) {
                continue;
            }
            $items = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator($dir, \FilesystemIterator::SKIP_DOTS), \RecursiveIteratorIterator::CHILD_FIRST);
            foreach ($items as $item) {
                $item->isDir() ? rmdir($item->getPathname()) : unlink($item->getPathname());
            }
            rmdir($dir);
        }
    }

    public function testWithoutGoThePushGoesAndNothingElseRuns(): void
    {
        [$exit, $lines] = $this->check(['go version' => [-1, '']]);
        self::assertSame([0, ['Go checks skipped: go not installed']], [$exit, $lines]);
        self::assertSame(['go version'], $this->commands());
    }

    public function testAGoThatFailsToAnswerCountsAsMissing(): void
    {
        [$exit, $lines] = $this->check(['go version' => [2, 'go: cannot find GOROOT']]);
        self::assertSame([0, [PrePushGoCheck::SKIPPED_NO_GO]], [$exit, $lines]);
    }

    public function testWithoutOriginDevelopThereIsNothingToCompareWithAndThePushGoes(): void
    {
        [$exit, $lines] = $this->check(['git merge-base' => [128, "fatal: Not a valid object name origin/develop\n"]]);
        self::assertSame(0, $exit);
        self::assertStringStartsWith('Go checks skipped: origin/develop not found', $lines[0]);
    }

    public function testAnUnchangedTreeRunsNoGoCheck(): void
    {
        [$exit, $lines] = $this->check(['git diff' => [0, "README.md\nsrc/Kernel/Services.php\n"]]);
        self::assertSame([0, ['Go checks: no Go file changed since origin/develop']], [$exit, $lines]);
        self::assertSame([], array_filter($this->commands(), static fn (string $c): bool => str_starts_with($c, 'gofmt') || str_starts_with($c, 'go vet')));
    }

    public function testOnlyTheChangedPackagesAreCheckedAndCleanOnesPass(): void
    {
        [$exit, $lines] = $this->check(['git diff' => [0, "mailserver/internal/health/health.go\nmailserver/README.md\nmailserver/gone/deleted.go\n"]]);
        self::assertSame(0, $exit);
        self::assertSame(['Go checks on 1 changed package(s): ./internal/health', 'Go checks passed.'], $lines);
        self::assertContains('gofmt -l mailserver/internal/health/health.go', $this->commands());
        self::assertContains('go vet ./internal/health', $this->commands());
        self::assertNotContains('go vet ./cmd/mk-mail', $this->commands());
    }

    public function testAVetFailureInAChangedPackageBlocksThePushAndShowsWhy(): void
    {
        [$exit, $lines] = $this->check([
            'git diff' => [0, "mailserver/internal/health/health.go\n"],
            'go vet ./internal/health@' . 'tree' => [1, "# ./internal/health\ninternal/health/health.go:3:2: unreachable code\n"],
            'git archive' => [0, $this->baseArchive(['mailserver/internal/health/health.go' => "package health\n"])],
            'go vet ./internal/health@' . 'base' => [0, ''],
        ]);
        self::assertSame(1, $exit);
        self::assertContains('go vet ./internal/health:', $lines);
        self::assertContains('  internal/health/health.go:3:2: unreachable code', $lines);
        self::assertSame('Push blocked by the Go checks above. Fix them and push again.', end($lines));
        self::assertSame([], glob($this->tmp . '/prepush-base-*') ?: [], 'The unpacked base tree is removed.');
    }

    public function testAVetFailureThatWasAlreadyRedOnDevelopDoesNotBlock(): void
    {
        [$exit, $lines] = $this->check([
            'git diff' => [0, "mailserver/internal/health/health.go\n"],
            'go vet ./internal/health@' . 'tree' => [1, "unreachable code\n"],
            'git archive' => [0, $this->baseArchive(['mailserver/internal/health/health.go' => "package health\n"])],
            'go vet ./internal/health@' . 'base' => [1, "unreachable code\n"],
        ]);
        self::assertSame(0, $exit);
        self::assertContains('go vet ./internal/health fails, as on origin/develop already: not blocking', $lines);
    }

    public function testAVetFailureInAPackageNewSinceDevelopBlocks(): void
    {
        [$exit] = $this->check([
            'git diff' => [0, "mailserver/cmd/mk-mail/main.go\n"],
            'go vet ./cmd/mk-mail@' . 'tree' => [1, "bad\n"],
            'git archive' => [0, $this->baseArchive(['mailserver/go.mod' => "module example.com/m\n"])],
        ]);
        self::assertSame(1, $exit);
    }

    public function testAnUnformattedChangedFileBlocksUnlessItWasUnformattedOnDevelop(): void
    {
        [$exit, $lines] = $this->check([
            'git diff' => [0, "mailserver/internal/health/health.go\n"],
            'gofmt -l mailserver/internal/health/health.go' => [0, "mailserver/internal/health/health.go\n"],
            'git show' => [128, 'fatal: path does not exist'],
        ]);
        self::assertSame(1, $exit);
        self::assertContains('gofmt: mailserver/internal/health/health.go is not formatted (run gofmt -w mailserver/internal/health/health.go)', $lines);

        $this->ran = [];
        [$exit, $lines] = $this->check([
            'git diff' => [0, "mailserver/internal/health/health.go\n"],
            'gofmt -l mailserver/internal/health/health.go' => [0, "mailserver/internal/health/health.go\n"],
            'git show' => [0, "package  health\n"],
            'gofmt -l ' . 'copy' => [0, "the-copy.go\n"],
        ]);
        self::assertSame(0, $exit);
        self::assertContains('gofmt: mailserver/internal/health/health.go is not formatted, as on origin/develop already: not blocking', $lines);
    }

    public function testAFileThatDoesNotParseBlocks(): void
    {
        [$exit, $lines] = $this->check([
            'git diff' => [0, "mailserver/internal/health/health.go\n"],
            'gofmt -l mailserver/internal/health/health.go' => [2, "mailserver/internal/health/health.go:1:1: expected 'package', found 'EOF'\n"],
        ]);
        self::assertSame(1, $exit);
        self::assertSame("gofmt: mailserver/internal/health/health.go:1:1: expected 'package', found 'EOF'", $lines[1]);
    }

    public function testWithoutGofmtTheFormatCheckIsSkippedNotBlocking(): void
    {
        [$exit, $lines] = $this->check([
            'git diff' => [0, "mailserver/internal/health/health.go\n"],
            'gofmt -l mailserver/internal/health/health.go' => [-1, ''],
        ]);
        self::assertSame(0, $exit);
        self::assertContains('gofmt skipped: gofmt not installed', $lines);
    }

    /**
     * @param array<string, array{0: int, 1: string}> $answers by command prefix; "go vet <pkg>@tree" and "@base" tell
     *        the working tree from the unpacked base tree, "gofmt -l copy" is the check of a file's base version
     * @return array{0: int, 1: list<string>}
     */
    private function check(array $answers): array
    {
        $answers += [
            'go version' => [0, "go version go1.27.4 linux/amd64\n"],
            'git merge-base' => [0, self::BASE . "\n"],
            'git diff' => [0, ''],
        ];
        $run = function (array $command, string $cwd) use ($answers): array {
            $line = implode(' ', $command);
            $this->ran[] = [$command, $cwd];
            if (str_starts_with($line, 'go vet ')) {
                $where = str_starts_with($cwd, $this->root . '/mailserver') ? 'tree' : 'base';
                return $answers[$line . '@' . $where] ?? [0, ''];
            }
            if (str_starts_with($line, 'gofmt -l ' . $this->tmp)) {
                return $answers['gofmt -l copy'] ?? [0, ''];
            }
            foreach ($answers as $prefix => $answer) {
                if (str_starts_with($line, $prefix)) {
                    return $answer;
                }
            }
            return [0, ''];
        };
        return (new PrePushGoCheck($this->root, $run, $this->tmp))->check();
    }

    /** @return list<string> */
    private function commands(): array
    {
        return array_map(static fn (array $r): string => implode(' ', $r[0]), $this->ran);
    }

    /** @param array<string, string> $files a tar of these files, as `git archive` would give */
    private function baseArchive(array $files): string
    {
        $tar = $this->tmp . '/fixture-' . bin2hex(random_bytes(4)) . '.tar';
        $phar = new \PharData($tar);
        foreach ($files as $path => $content) {
            $phar->addFromString($path, $content);
        }
        unset($phar);
        $bytes = (string) file_get_contents($tar);
        unlink($tar);
        return $bytes;
    }
}
