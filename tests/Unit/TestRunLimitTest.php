<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Testing\TestRunLimit;
use PHPUnit\Framework\TestCase;

/** #2083: a bin/test run has a time limit, and marks what it starts with an end time an hour after it. */
final class TestRunLimitTest extends TestCase
{
    private const int NOW = 1_800_000_000;

    public function testTheLimitIsTwoHoursPlusTheFuzzingAskedFor(): void
    {
        self::assertSame(7200, TestRunLimit::seconds([]));
        self::assertSame(7200, TestRunLimit::seconds(['--go']));
        self::assertSame(7200, TestRunLimit::seconds(['--clamav-image']));
        self::assertSame(7230, TestRunLimit::seconds(['--go-fuzz', './a', 'FuzzA']));
        self::assertSame(7800, TestRunLimit::seconds(['--go-fuzz', './a', 'FuzzA', '600']));
        self::assertSame(7200 + 3 * 3600, TestRunLimit::seconds(['--go-fuzz-many', '3600', 'corpus', './a:FuzzA', './a:FuzzB', './b:FuzzC']));
        self::assertSame(7200, TestRunLimit::seconds(['--go-fuzz-many']));
    }

    public function testTheVariableCanOnlyShortenTheLimit(): void
    {
        self::assertSame(5, TestRunLimit::seconds([], '5'));
        self::assertSame(7200, TestRunLimit::seconds([], '999999'));
        self::assertSame(7200, TestRunLimit::seconds([], '0'));
        self::assertSame(7200, TestRunLimit::seconds([], 'soon'));
    }

    public function testTheMarkIsAnHourAfterTheLimit(): void
    {
        $mark = TestRunLimit::mark(self::NOW, 7200);
        self::assertSame(self::NOW + 10800, $mark);
        self::assertMatchesRegularExpression('/^[0-9]{10}$/', (string) $mark, 'what the cleanup reads');
    }

    public function testACommandThatEndsInTimeGivesItsOutputAndExitCode(): void
    {
        $ran = TestRunLimit::run([PHP_BINARY, '-r', 'echo "out\n"; fwrite(STDERR, "err\n"); echo stream_get_contents(STDIN); exit(3);'], __DIR__, time() + 60, 'in');
        self::assertSame(['output' => "out\nerr\nin", 'exit' => 3, 'timedOut' => false], $ran);
    }

    public function testACommandOverTheDeadlineIsKilled(): void
    {
        $started = time();
        $ran = TestRunLimit::run([PHP_BINARY, '-r', 'echo "begun"; sleep(30);'], __DIR__, time() + 2);
        self::assertTrue($ran['timedOut']);
        self::assertSame(-1, $ran['exit']);
        self::assertSame('begun', $ran['output']);
        self::assertLessThan(20, time() - $started);
    }

    public function testARunOverItsLimitTakesItsProjectDownAndFails(): void
    {
        [$printed, $exit, $calls] = self::binTest([], ['MAILKERN_TEST_LIMIT_SECONDS' => '2']);
        self::assertSame(1, $exit, $printed);
        self::assertStringContainsString('status=failed tests=0 assertions=0 skipped=0 reason=time-limit', $printed);
        self::assertMatchesRegularExpression('/^Test project: (mailkern-test-[0-9a-f]{8})$/m', $printed);
        preg_match('/^Test project: (\S+)$/m', $printed, $m);
        self::assertMatchesRegularExpression('/^(\d{10}) compose .* --project-name ' . $m[1] . ' run .*\n\1 ps --all --quiet --filter label=com\.docker\.compose\.project=' . $m[1] . '\n\1 rm --force --volumes 0123456789ab\n\1 compose .* --project-name ' . $m[1] . ' --profile mailserver down --volumes/m', $calls, 'started with a mark, then its containers removed and the project taken down');
    }

    public function testHelpPrintsTheUsageAndStartsNothing(): void
    {
        foreach ([['--help'], ['-h'], ['--testsuite', 'unit', '--help'], ['--go', '--help']] as $args) {
            [$printed, $exit, $calls] = self::binTest($args);
            self::assertSame(0, $exit, $printed);
            self::assertStringStartsWith('Usage: php bin/test', $printed);
            self::assertSame('', $calls, implode(' ', $args) . ' must not call docker');
        }
    }

    /**
     * Runs bin/test as on a host, with a docker of the test's own that records its calls and whose `run` hangs.
     *
     * @param list<string> $args
     * @param array<string, string> $environment
     * @return array{string, int, string} what bin/test printed, its exit code and docker's calls
     */
    private static function binTest(array $args, array $environment = []): array
    {
        if (PHP_OS_FAMILY === 'Windows') {
            self::markTestSkipped('the stand-in docker is a shell script');
        }
        $folder = sys_get_temp_dir() . '/mailkern-docker-' . bin2hex(random_bytes(4));
        mkdir($folder);
        $log = "$folder/calls";
        file_put_contents("$folder/docker", "#!/bin/sh\necho \"\$MAILKERN_TEST_UNTIL \$*\" >> '$log'\ncase \"\$*\" in *' run '*) exec sleep 30;; *'compose.project=mailkern-test-'*) echo 0123456789ab;; esac\n");
        chmod("$folder/docker", 0o755);
        $process = proc_open(
            [PHP_BINARY, dirname(__DIR__, 2) . '/bin/test', ...$args],
            [1 => ['pipe', 'w'], 2 => ['redirect', 1]],
            $pipes,
            null,
            array_merge(getenv(), ['PATH' => "$folder:/usr/bin:/bin", 'MAILKERN_TEST_IN_CONTAINER' => '0'], $environment),
        );
        self::assertIsResource($process);
        $printed = (string) stream_get_contents($pipes[1]);
        fclose($pipes[1]);
        $exit = proc_close($process);
        $calls = is_file($log) ? (string) file_get_contents($log) : '';
        @unlink($log);
        unlink("$folder/docker");
        rmdir($folder);
        return [$printed, $exit, $calls];
    }
}
