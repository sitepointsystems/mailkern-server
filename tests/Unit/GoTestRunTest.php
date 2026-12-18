<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Testing\GoTestRun;
use PHPUnit\Framework\TestCase;

/**
 * The Go test guard of `php bin/test --go` (M0 slice 2). The fixtures in Fixtures/go-test-json are real streams of
 * `go test -json ./...` from Go 1.27.4 in the approved image, recorded on 2026-12-05 from small modules made
 * for each case: a passing module (with subtests, a skipped test, a fuzz target's seed run and a package without
 * tests), a failing test, a panic, a build failure, a test file without tests, and a test that calls os.Exit.
 */
final class GoTestRunTest extends TestCase
{
    public function testAGreenRunPassesAndCountsTopLevelTestsAndSkips(): void
    {
        $v = GoTestRun::verdict($this->fixture('pass'), 0, 1);
        // TestOne, TestWithSubtests (its two subtests are not counted), TestSkipped, FuzzSeed.
        self::assertSame(['passed', 4, 0, 1, 'ok', 0], [$v->status, $v->tests, $v->assertions, $v->skipped, $v->reason, $v->exitCode()]);
        self::assertSame('MAILKERN-TESTS: status=passed tests=4 assertions=0 skipped=1 reason=ok', $v->line());
    }

    public function testARunWithoutASummaryFailsEvenWithExitCodeZero(): void
    {
        $nothing = GoTestRun::verdict("go: cannot find main module\n", 0, 3);
        self::assertSame('failed', $nothing->status);
        self::assertStringStartsWith('no-summary: go test printed no package result', $nothing->reason);

        // The stream of a container killed in the middle: the package started and never got its result.
        $lines = explode("\n", $this->fixture('pass'));
        $cut = implode("\n", array_slice($lines, 0, 12));
        $v = GoTestRun::verdict($cut, 0, 1);
        self::assertSame('failed', $v->status);
        self::assertStringStartsWith('no-summary: no result for example.com/pass/a', $v->reason);
    }

    public function testZeroTestsFailWhenTestFilesExist(): void
    {
        $v = GoTestRun::verdict($this->fixture('no-tests'), 0, 1);
        self::assertSame(['failed', 0], [$v->status, $v->tests]);
        self::assertSame('zero-tests: 1 test file(s) exist but no test ran', $v->reason);
    }

    public function testZeroTestsAreAcceptedOnlyWithoutTestFiles(): void
    {
        $v = GoTestRun::verdict($this->fixture('no-tests'), 0, 0);
        self::assertSame(['none', 0], [$v->status, $v->exitCode()]);
    }

    public function testABuildFailureIsAFailure(): void
    {
        $v = GoTestRun::verdict($this->fixture('build-failed'), 1, 1);
        self::assertSame('failed', $v->status);
        self::assertSame('build-failed: example.com/build/a', $v->reason);
        self::assertStringContainsString('cannot use "not an int"', GoTestRun::report($this->fixture('build-failed')));
    }

    public function testAPanicThatKillsTheTestBinaryIsAFailure(): void
    {
        $v = GoTestRun::verdict($this->fixture('panic'), 1, 1);
        self::assertSame('failed', $v->status);
        // TestBefore passed; TestPanics failed with the panic; TestAfter never ran, so it is not counted.
        self::assertSame(2, $v->tests);
        self::assertSame('1 test(s) failed: TestPanics, with a panic', $v->reason);
    }

    public function testATestThatEndsTheBinaryWithOsExitIsAFailure(): void
    {
        $v = GoTestRun::verdict($this->fixture('exit-mid-run'), 1, 1);
        self::assertSame('failed', $v->status);
        self::assertSame('1 test(s) failed: TestExits, with a panic', $v->reason);
    }

    public function testAFailingTestFailsAndTheReportShowsItsOutput(): void
    {
        $v = GoTestRun::verdict($this->fixture('fail'), 1, 1);
        self::assertSame(['failed', 2], [$v->status, $v->tests]);
        self::assertSame('1 test(s) failed: TestBad', $v->reason);
        $report = GoTestRun::report($this->fixture('fail'));
        self::assertStringContainsString('--- example.com/fail/a TestBad', $report);
        self::assertStringContainsString('expected 1, got 2', $report);
        self::assertStringContainsString("FAIL\texample.com/fail/a", $report);
        self::assertStringNotContainsString('"Action"', $report);
    }

    public function testAGreenStreamWithANonZeroExitIsNotTrusted(): void
    {
        $v = GoTestRun::verdict($this->fixture('pass'), 2, 1);
        self::assertSame(['failed', 'go-test-exit-2'], [$v->status, $v->reason]);
    }

    public function testATestThatNeverEndsWhileItsPackageHasAResultIsAFailure(): void
    {
        $stream = implode("\n", [
            '{"Action":"start","Package":"example.com/m"}',
            '{"Action":"run","Package":"example.com/m","Test":"TestA"}',
            '{"Action":"run","Package":"example.com/m","Test":"TestB"}',
            '{"Action":"pass","Package":"example.com/m","Test":"TestA"}',
            '{"Action":"pass","Package":"example.com/m"}',
        ]);
        $v = GoTestRun::verdict($stream, 0, 1);
        self::assertSame(['failed', 'test-binary-died: TestB never ended'], [$v->status, $v->reason]);
    }

    public function testLinesThatAreNotEventsAreIgnoredByTheVerdictAndShownInTheReport(): void
    {
        $stream = "docker: some warning\n{not json\n" . $this->fixture('pass') . "\n" . str_repeat('x', 100) . "\n";
        self::assertSame('passed', GoTestRun::verdict($stream, 0, 1)->status);
        self::assertStringContainsString('docker: some warning', GoTestRun::report($stream));
    }

    public function testTheReportListsEachPackageResult(): void
    {
        $report = GoTestRun::report($this->fixture('pass'));
        self::assertStringContainsString("ok  \texample.com/pass/a", $report);
        self::assertStringContainsString("?   \texample.com/pass/b\t[no test files]", $report);
        self::assertStringNotContainsString('=== RUN', $report);
    }

    public function testTheCommandRunsGoTestInTheTestsGoServiceOfTheRunsOwnProject(): void
    {
        $compose = ['docker', 'compose', '-f', '/repo/compose.local.yml'];
        $command = GoTestRun::command($compose, 'mailkern-test-0123abcd', []);
        self::assertSame(
            ['docker', 'compose', '-f', '/repo/compose.local.yml', '--project-name', 'mailkern-test-0123abcd', '--progress', 'quiet', 'run', '--rm', 'tests-go', 'go', 'test', '-json', './...'],
            $command,
        );
        $filtered = GoTestRun::command($compose, 'mailkern-test-0123abcd', ['-run', 'TestX', './internal/health']);
        self::assertSame(['go', 'test', '-json', '-run', 'TestX', './internal/health'], array_slice($filtered, -6));
        $flagsOnly = GoTestRun::command($compose, 'mailkern-test-0123abcd', ['-run', 'TestX']);
        self::assertSame(['go', 'test', '-json', '-run', 'TestX', './...'], array_slice($flagsOnly, -6));
    }

    public function testTheRaceCommandRunsTheStoreHealthAndMkMailInTheRaceService(): void
    {
        $compose = ['docker', 'compose', '-f', '/repo/compose.local.yml'];
        self::assertSame(
            ['docker', 'compose', '-f', '/repo/compose.local.yml', '--project-name', 'mailkern-test-0123abcd', '--progress', 'quiet', 'run', '--rm', 'tests-go-race',
                'go', 'test', '-json', '-race', '-timeout=90m', './internal/store/...', './internal/health', './server'],
            GoTestRun::raceCommand($compose, 'mailkern-test-0123abcd', []),
        );
        // a package named, and a limit of its own
        self::assertSame(
            ['tests-go-race', 'go', 'test', '-json', '-race', '-run', 'TestX', '-timeout', '0', './internal/store'],
            array_slice(GoTestRun::raceCommand($compose, 'p', ['-run', 'TestX', '-timeout', '0', './internal/store']), -10),
        );
        self::assertSame(
            ['-race', '-timeout=90m', '-run', 'TestX', './internal/store/...', './internal/health', './server'],
            array_slice(GoTestRun::raceCommand($compose, 'p', ['-run', 'TestX']), -7),
        );
    }

    public function testFuzzTargetsAreReadFromGoTestListWithTheirPackages(): void
    {
        // What `go test -list ^Fuzz ./...` printed for the module on 2026-12-05.
        $list = "ok  \tgithub.com/sitepointsystems/mailkern-server/mailserver/cmd/mk-admin\t0.004s\n"
            . "ok  \tgithub.com/sitepointsystems/mailkern-server/mailserver/cmd/mk-mail\t0.005s\n"
            . "FuzzParseGoMod\nFuzzParseDependencies\n"
            . "ok  \tgithub.com/sitepointsystems/mailkern-server/mailserver/internal/depspolicy\t0.004s\n"
            . "?   \tgithub.com/sitepointsystems/mailkern-server/mailserver/internal/nothing\t[no test files]\n"
            . "FuzzRoot\nok  \tgithub.com/sitepointsystems/mailkern-server/mailserver\t0.002s\n"
            . "FuzzElsewhere\nok  \texample.com/other\t0.001s\n";
        self::assertSame([
            ['package' => './internal/depspolicy', 'target' => 'FuzzParseGoMod'],
            ['package' => './internal/depspolicy', 'target' => 'FuzzParseDependencies'],
            ['package' => '.', 'target' => 'FuzzRoot'],
        ], GoTestRun::fuzzTargets($list, 'github.com/sitepointsystems/mailkern-server/mailserver'));
        self::assertSame([], GoTestRun::fuzzTargets("FAIL\n", 'github.com/sitepointsystems/mailkern-server/mailserver'));
        self::assertSame('github.com/sitepointsystems/mailkern-server/mailserver', GoTestRun::modulePath("module github.com/sitepointsystems/mailkern-server/mailserver\n\ngo 1.27.4\n"));
        self::assertNull(GoTestRun::modulePath("go 1.27.4\n"));
    }

    public function testAFuzzRunPassesItsInputsAsEnvironmentAndKeepsTheFailingInput(): void
    {
        $compose = ['docker', 'compose', '-f', '/repo/compose.local.yml'];
        $command = GoTestRun::fuzzCommand($compose, 'mailkern-test-0123abcd', './internal/depspolicy', 'FuzzParseGoMod', 30, '/out-dir');
        $joined = implode(' ', $command);
        self::assertStringContainsString('--volume /out-dir:/out', $joined);
        self::assertStringContainsString('--env FUZZ_PACKAGE=./internal/depspolicy --env FUZZ_TARGET=FuzzParseGoMod --env FUZZ_SECONDS=30', $joined);
        self::assertSame(['tests-go', 'sh', '-c'], array_slice($command, -4, 3));
        $script = end($command);
        // The values reach the shell only through the environment, never pasted into the script.
        self::assertStringNotContainsString('FuzzParseGoMod', $script);
        self::assertStringContainsString('cp -r /src /tmp/module', $script);
        self::assertStringContainsString('-fuzztime "${FUZZ_SECONDS}s"', $script);
        self::assertStringContainsString('cp -r "${FUZZ_PACKAGE}/testdata/fuzz/${FUZZ_TARGET}/." "/out/${FUZZ_TARGET}/"', $script);

        self::assertSame(['go', 'test', '-list', '^Fuzz', './...'], array_slice(GoTestRun::listFuzzCommand($compose, 'p'), -5));
    }

    /** @return iterable<string, array{0: string, 1: string, 2: int}> */
    public static function badFuzzArguments(): iterable
    {
        yield 'a path out of the module' => ['../etc', 'FuzzX', 30];
        yield 'an absolute path' => ['/etc', 'FuzzX', 30];
        yield 'a shell character in the package' => ['./x;rm', 'FuzzX', 30];
        yield 'not a fuzz target' => ['./x', 'TestX', 30];
        yield 'a shell character in the target' => ['./x', 'Fuzz$(id)', 30];
        yield 'no time' => ['./x', 'FuzzX', 0];
        yield 'too long' => ['./x', 'FuzzX', GoTestRun::MAX_FUZZ_SECONDS + 1];
    }

    #[\PHPUnit\Framework\Attributes\DataProvider('badFuzzArguments')]
    public function testFuzzArgumentsAreChecked(string $package, string $target, int $seconds): void
    {
        $this->expectException(\InvalidArgumentException::class);
        GoTestRun::fuzzCommand(['docker', 'compose'], 'p', $package, $target, $seconds, '/out');
    }

    public function testTheToolchainImageIsReadFromTheDockerfile(): void
    {
        self::assertSame('golang:1.27.4-alpine3.24@sha256:' . str_repeat('ab', 32), GoTestRun::toolchainImage("# x\nFROM golang:1.27.4-alpine3.24@sha256:" . str_repeat('ab', 32) . " AS toolchain\nFROM scratch\n"));
        self::assertNull(GoTestRun::toolchainImage("FROM scratch\n"));
    }

    private function fixture(string $name): string
    {
        $path = __DIR__ . '/Fixtures/go-test-json/' . $name . '.jsonl';
        $data = file_get_contents($path);
        self::assertIsString($data, "fixture $name");
        return $data;
    }
}
