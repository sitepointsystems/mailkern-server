<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Testing;

/**
 * The time limit of one bin/test run, and the end time it marks its containers and networks with (#2083).
 *
 * A run that is cut off (its bin/test is killed or loses its output) never reaches its own tear-down. So every
 * container and network bin/test starts carries the label nexus.test.until, filled from MAILKERN_TEST_UNTIL,
 * which only bin/test sets: the time, in epoch seconds, after which this PC's Docker cleanup may remove them.
 * The cleanup expects a marked run to stop itself an hour before that, which is what run() is for. Volumes are
 * not marked; the next bin/test removes those.
 */
final class TestRunLimit
{
    public const string MARK_VARIABLE = 'MAILKERN_TEST_UNTIL';
    /** Longer than the slowest run without fuzzing; the time a fuzz run asks for comes on top. */
    public const int SECONDS = 7200;
    /** How long after its limit a run's mark passes. */
    public const int MARK_MARGIN_SECONDS = 3600;

    /**
     * How long this run may take.
     *
     * @param list<string> $args bin/test's arguments
     * @param ?string $shorter MAILKERN_TEST_LIMIT_SECONDS: it can only shorten the limit, so a mark never comes early
     */
    public static function seconds(array $args, ?string $shorter = null): int
    {
        $fuzz = match ($args[0] ?? null) {
            '--go-fuzz' => (int) ($args[3] ?? 30),
            '--go-fuzz-many' => (int) ($args[1] ?? 0) * max(0, count($args) - 3),
            default => 0,
        };
        $limit = self::SECONDS + max(0, $fuzz);
        return (int) $shorter > 0 ? min($limit, (int) $shorter) : $limit;
    }

    public static function mark(int $now, int $limit): int
    {
        return $now + $limit + self::MARK_MARGIN_SECONDS;
    }

    /**
     * Runs a command, stderr with stdout, and kills it with its child processes when the deadline passes.
     * The output goes through a file: a pipe cannot be read with a time limit on Windows.
     *
     * @param list<string> $command
     * @param ?int $deadline a Unix time; null for no limit
     * @param ?string $stdin what the command reads; null for this process's own input
     * @param bool $echo print the output as it comes
     * @return array{output: string, exit: int, timedOut: bool} exit is -1 when it could not start or was killed
     */
    public static function run(array $command, string $cwd, ?int $deadline, ?string $stdin = null, bool $echo = false): array
    {
        $file = (string) tempnam(sys_get_temp_dir(), 'mkt');
        $input = $stdin === null ? ['file', 'php://stdin', 'r'] : ['pipe', 'r'];
        $process = proc_open($command, [0 => $input, 1 => ['file', $file, 'w'], 2 => ['redirect', 1]], $pipes, $cwd);
        if (!is_resource($process)) {
            @unlink($file);
            return ['output' => '', 'exit' => -1, 'timedOut' => false];
        }
        if ($stdin !== null) {
            fwrite($pipes[0], $stdin);
            fclose($pipes[0]);
        }
        $reader = fopen($file, 'r');
        $output = '';
        $read = static function () use ($reader, &$output, $echo): void {
            fseek($reader, strlen($output)); // also clears the end-of-file mark
            $chunk = (string) stream_get_contents($reader);
            $output .= $chunk;
            if ($echo) {
                echo $chunk;
            }
        };
        $timedOut = false;
        $pause = 1000;
        while (($status = proc_get_status($process))['running']) {
            if ($deadline !== null && time() >= $deadline) {
                $timedOut = true;
                self::kill($process, $status['pid']);
                break;
            }
            $read();
            usleep($pause);
            $pause = min(100_000, $pause * 2);
        }
        $closed = proc_close($process);
        $read();
        fclose($reader);
        @unlink($file);
        $exit = $status['running'] ? $closed : $status['exitcode'];
        return ['output' => $output, 'exit' => $timedOut ? -1 : $exit, 'timedOut' => $timedOut];
    }

    /** @param resource $process */
    private static function kill($process, int $pid): void
    {
        if (PHP_OS_FAMILY === 'Windows') {
            // docker.exe runs compose as a child of its own, which proc_terminate would leave running.
            $killer = proc_open(['taskkill', '/F', '/T', '/PID', (string) $pid], [1 => ['pipe', 'w'], 2 => ['redirect', 1]], $pipes);
            if (is_resource($killer)) {
                stream_get_contents($pipes[1]);
                fclose($pipes[1]);
                proc_close($killer);
            }
            return;
        }
        proc_terminate($process, 9);
    }
}
