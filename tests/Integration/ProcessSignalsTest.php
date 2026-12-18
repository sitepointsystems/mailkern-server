<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Tests\Support\IntegrationTestCase;

/**
 * The worker and the scheduler as the containers run them (bin/worker, bin/scheduler), stopped the way
 * Docker stops them: SIGTERM from compose's stop_signal, SIGQUIT from the image's STOPSIGNAL, SIGINT
 * from a terminal. Each must log that it stopped and exit 0 within a few seconds.
 */
final class ProcessSignalsTest extends IntegrationTestCase
{
    /** @return iterable<string, array{0: string, 1: int}> */
    public static function processesAndSignals(): iterable
    {
        foreach (['worker', 'scheduler'] as $command) {
            foreach (['SIGTERM' => SIGTERM, 'SIGQUIT' => SIGQUIT, 'SIGINT' => SIGINT] as $name => $signal) {
                yield "$command on $name" => [$command, $signal];
            }
        }
    }

    #[\PHPUnit\Framework\Attributes\DataProvider('processesAndSignals')]
    public function testTheProcessStopsCleanlyOnTheSignal(string $command, int $signal): void
    {
        $process = proc_open([PHP_BINARY, dirname(__DIR__, 2) . '/bin/' . $command], [1 => ['pipe', 'w'], 2 => ['pipe', 'w']], $pipes, null, ['LOG_LEVEL' => 'info'] + getenv());
        self::assertIsResource($process);
        stream_set_blocking($pipes[2], false);
        $log = '';
        $started = microtime(true);
        while (!str_contains($log, $command === 'worker' ? 'worker started' : 'scheduler active') && microtime(true) - $started < 10) {
            $log .= (string) stream_get_contents($pipes[2]);
            usleep(50000);
        }
        self::assertStringContainsString($command === 'worker' ? 'worker started' : 'scheduler active', $log, 'The process did not start.');

        proc_terminate($process, $signal);
        $stoppedAt = microtime(true);
        $status = proc_get_status($process);
        while ($status['running'] && microtime(true) - $stoppedAt < 8) {
            usleep(50000);
            $log .= (string) stream_get_contents($pipes[2]);
            $status = proc_get_status($process);
        }
        $log .= (string) stream_get_contents($pipes[2]);
        if ($status['running']) {
            proc_terminate($process, SIGKILL);
        }
        fclose($pipes[1]);
        fclose($pipes[2]);
        proc_close($process);

        self::assertFalse($status['running'], "$command ignored the signal for 8 seconds.\n$log");
        self::assertSame(0, $status['exitcode'], $log);
        self::assertStringContainsString($command . ' stopped', $log);
    }
}
