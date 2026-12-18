<?php

declare(strict_types=1);

namespace Mailkern\Tests\Support;

/**
 * A real HTTP receiver for webhook tests: PHP's built-in server on 127.0.0.1 and a random port, with the
 * router tests/Support/webhook_receiver.php, which logs each request. Deliveries reach it through the real
 * curl client: the test environment's LocalOnlyWebhookHttp lets this machine through and nothing else. One
 * server per test class; stop() in tearDownAfterClass.
 */
final class WebhookReceiver
{
    /** @var resource|null */
    private static $process = null;
    private static int $port = 0;
    private static string $log = '';

    public static function start(): void
    {
        if (is_resource(self::$process)) {
            return;
        }
        self::$log = sys_get_temp_dir() . '/mailkern-webhook-receiver-' . getmypid() . '.log';
        self::$port = random_int(20000, 40000);
        $env = getenv();
        $env['RECEIVER_LOG'] = self::$log;
        $process = proc_open(
            [PHP_BINARY, '-S', '127.0.0.1:' . self::$port, __DIR__ . '/webhook_receiver.php'],
            [0 => ['pipe', 'r'], 1 => ['file', '/dev/null', 'a'], 2 => ['file', '/dev/null', 'a']],
            $pipes,
            null,
            $env,
        );
        if (!is_resource($process)) {
            throw new \RuntimeException('Could not start the webhook receiver.');
        }
        self::$process = $process;
        for ($i = 0; $i < 50; $i++) {
            $socket = @fsockopen('127.0.0.1', self::$port, $errno, $errstr, 0.2);
            if (is_resource($socket)) {
                fclose($socket);
                return;
            }
            usleep(100_000);
        }
        throw new \RuntimeException('The webhook receiver did not come up.');
    }

    public static function stop(): void
    {
        if (is_resource(self::$process)) {
            proc_terminate(self::$process);
            proc_close(self::$process);
        }
        self::$process = null;
        @unlink(self::$log);
    }

    /** Forget what was received. */
    public static function reset(): void
    {
        @unlink(self::$log);
    }

    public static function url(string $path): string
    {
        return 'http://127.0.0.1:' . self::$port . $path;
    }

    /** @return list<array{path: string, headers: array<string, string>, body: string}> */
    public static function received(): array
    {
        if (self::$log === '' || !is_file(self::$log)) {
            return [];
        }
        $lines = array_filter(explode("\n", (string) file_get_contents(self::$log)));
        return array_values(array_map(static fn (string $l): array => (array) json_decode($l, true), $lines));
    }
}
