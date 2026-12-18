<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Testing\TestRunVerdict;
use PHPUnit\Framework\TestCase;

final class TestRunVerdictTest extends TestCase
{
    public function testAGreenRunWithASummaryPasses(): void
    {
        $v = TestRunVerdict::fromRun("PHPUnit 13\n\n...\n\nOK (3 tests, 7 assertions)\n", 0, 2);
        self::assertSame(['passed', 3, 7, 0], [$v->status, $v->tests, $v->assertions, $v->exitCode()]);
    }

    public function testAFailingRunFailsWithItsCounts(): void
    {
        $v = TestRunVerdict::fromRun("FAILURES!\nTests: 4, Assertions: 9, Failures: 1.\n", 1, 2);
        self::assertSame(['failed', 4, 9, 'phpunit-exit-1', 1], [$v->status, $v->tests, $v->assertions, $v->reason, $v->exitCode()]);
    }

    public function testARunWithoutASummaryFailsEvenWithExitCodeZero(): void
    {
        $v = TestRunVerdict::fromRun("PHPUnit 13\nPHP Fatal error: something\n", 0, 2);
        self::assertSame('failed', $v->status);
        self::assertStringStartsWith('no-summary', $v->reason);
        self::assertSame(1, $v->exitCode());
    }

    public function testZeroTestsFailWhenTestFilesExist(): void
    {
        $v = TestRunVerdict::fromRun("No tests executed!\n", 1, 5);
        self::assertSame('failed', $v->status);
        self::assertStringStartsWith('zero-tests: 5 test file(s)', $v->reason);
    }

    public function testZeroTestsAreAcceptedOnlyWithoutTestFiles(): void
    {
        $v = TestRunVerdict::fromRun("No tests executed!\n", 1, 0);
        self::assertSame(['none', 0], [$v->status, $v->exitCode()]);
    }

    public function testColourCodesDoNotHideTheSummary(): void
    {
        $v = TestRunVerdict::fromRun("\e[30;42mOK (1 test, 1 assertion)\e[0m\n", 0, 1);
        self::assertSame(['passed', 1, 1], [$v->status, $v->tests, $v->assertions]);
    }

    public function testTheVerdictLineRoundTripsAndTheLastOneCounts(): void
    {
        $first = TestRunVerdict::fromRun("OK (2 tests, 2 assertions)\n", 0, 1);
        $second = TestRunVerdict::fromRun("Tests: 2, Assertions: 2, Errors: 1.\n", 2, 1);
        $parsed = TestRunVerdict::parseLine("noise\n" . $first->line() . "\nmore\n" . $second->line() . "\n");
        self::assertNotNull($parsed);
        self::assertSame($second->line(), $parsed->line());
        self::assertNull(TestRunVerdict::parseLine("no verdict here\n"));
    }

    public function testTheLineSaysHowManyTestsWereSkipped(): void
    {
        // PHPUnit 13's summary when every test of a suite is skipped (the mail server's specification today).
        $v = TestRunVerdict::fromRun("OK, but there were issues!\nTests: 18, Assertions: 0, Skipped: 18.\n", 0, 9);
        self::assertSame(['passed', 18, 0, 18], [$v->status, $v->tests, $v->assertions, $v->skipped]);
        self::assertSame('MAILKERN-TESTS: status=passed tests=18 assertions=0 skipped=18 reason=ok', $v->line());

        $mixed = TestRunVerdict::fromRun("FAILURES!\nTests: 6, Assertions: 9, Failures: 1, Skipped: 2, Incomplete: 1.\n", 1, 2);
        self::assertSame(['failed', 6, 2], [$mixed->status, $mixed->tests, $mixed->skipped]);

        $green = TestRunVerdict::fromRun("OK (3 tests, 7 assertions)\n", 0, 2);
        self::assertSame(0, $green->skipped);
        self::assertStringContainsString(' skipped=0 reason=ok', $green->line());
    }

    public function testTheSkippedCountRoundTripsAndAnOlderLineStillReads(): void
    {
        $v = TestRunVerdict::fromRun("Tests: 5, Assertions: 3, Skipped: 4.\n", 0, 1);
        $parsed = TestRunVerdict::parseLine($v->line() . "\n");
        self::assertNotNull($parsed);
        self::assertSame([5, 3, 4, 'ok'], [$parsed->tests, $parsed->assertions, $parsed->skipped, $parsed->reason]);

        $old = TestRunVerdict::parseLine("MAILKERN-TESTS: status=passed tests=2 assertions=3 reason=ok\n");
        self::assertNotNull($old);
        self::assertSame(['passed', 2, 3, 0, 'ok'], [$old->status, $old->tests, $old->assertions, $old->skipped, $old->reason]);
    }

    public function testAnotherRunnersVerdictHasNoAssertionsAndOnlyKnownStatuses(): void
    {
        $v = TestRunVerdict::of('passed', 28, 1, 'ok');
        self::assertSame('MAILKERN-TESTS: status=passed tests=28 assertions=0 skipped=1 reason=ok', $v->line());
        $this->expectException(\InvalidArgumentException::class);
        TestRunVerdict::of('green', 1, 0, 'ok');
    }
}
