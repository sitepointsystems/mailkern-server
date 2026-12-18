<?php

declare(strict_types=1);

namespace Mailkern\Testing;

/**
 * The summary guard behind bin/test: reads what PHPUnit printed and how it exited, and decides.
 *
 * A run passes only when PHPUnit exited with 0 and printed a summary line that can be read. A run
 * without a summary fails whatever its exit code. Zero tests is accepted only while the repository has
 * no test files at all; once tests exist, a filter or suite that runs none fails.
 *
 * The verdict line also says how many of the tests were skipped, so a suite that "passed" with every
 * test skipped (the mail server's specification, until it is built) reads as what it is:
 *
 *   MAILKERN-TESTS: status=<passed|failed|none> tests=<n> assertions=<n> skipped=<n> reason=<text>
 *
 * GoTestRun gives the same line for Go runs, with assertions=0 (Go counts none).
 */
final readonly class TestRunVerdict
{
    public const string PREFIX = 'MAILKERN-TESTS:';

    private function __construct(
        public string $status,
        public int $tests,
        public int $assertions,
        public string $reason,
        public int $skipped = 0,
    ) {
    }

    public static function fromRun(string $output, int $exitCode, int $testFiles): self
    {
        $plain = (string) preg_replace('/\e\[[0-9;]*m/', '', $output);
        $tests = null;
        $assertions = 0;
        $skipped = 0;
        if (preg_match('/^OK \((\d+) tests?, (\d+) assertions?\)/m', $plain, $m) === 1) {
            $tests = (int) $m[1];
            $assertions = (int) $m[2];
        } elseif (preg_match('/^Tests: (\d+), Assertions: (\d+)(.*)$/m', $plain, $m) === 1) {
            $tests = (int) $m[1];
            $assertions = (int) $m[2];
            if (preg_match('/\bSkipped: (\d+)/', $m[3], $s) === 1) {
                $skipped = (int) $s[1];
            }
        } elseif (preg_match('/^No tests executed!/m', $plain) === 1) {
            $tests = 0;
        }

        if ($tests === null) {
            return new self('failed', 0, 0, "no-summary: PHPUnit printed no summary line, which counts as a failure (exit code $exitCode)");
        }
        // Before the exit code: PHPUnit exits 1 for an empty named suite, which is not a failure while
        // the repository has no tests at all.
        if ($tests === 0) {
            if ($testFiles > 0) {
                return new self('failed', 0, 0, "zero-tests: $testFiles test file(s) exist but no test ran");
            }
            return new self('none', 0, 0, 'the repository has no tests yet');
        }
        if ($exitCode !== 0) {
            return new self('failed', $tests, $assertions, 'phpunit-exit-' . $exitCode, $skipped);
        }
        return new self('passed', $tests, $assertions, 'ok', $skipped);
    }

    public static function failed(string $reason): self
    {
        return new self('failed', 0, 0, $reason);
    }

    /** A verdict from another runner's own counts (GoTestRun): no assertions are counted there. */
    public static function of(string $status, int $tests, int $skipped, string $reason): self
    {
        if (!in_array($status, ['passed', 'failed', 'none'], true)) {
            throw new \InvalidArgumentException("Unknown status $status");
        }
        return new self($status, $tests, 0, $reason, $skipped);
    }

    /**
     * Find the verdict line another run printed (the container run, seen from the host). A line without
     * skipped= (before M0 slice 2) still reads, as zero skipped.
     */
    public static function parseLine(string $output): ?self
    {
        $plain = (string) preg_replace('/\e\[[0-9;]*m/', '', $output);
        if (preg_match_all('/^' . preg_quote(self::PREFIX, '/') . ' status=(passed|failed|none) tests=(\d+) assertions=(\d+)(?: skipped=(\d+))? reason=(.*)$/m', $plain, $m, PREG_SET_ORDER) < 1) {
            return null;
        }
        $last = end($m);
        return new self($last[1], (int) $last[2], (int) $last[3], trim($last[5]), (int) ($last[4] !== '' ? $last[4] : 0));
    }

    public function line(): string
    {
        return sprintf('%s status=%s tests=%d assertions=%d skipped=%d reason=%s', self::PREFIX, $this->status, $this->tests, $this->assertions, $this->skipped, $this->reason);
    }

    public function exitCode(): int
    {
        return $this->status === 'failed' ? 1 : 0;
    }
}
