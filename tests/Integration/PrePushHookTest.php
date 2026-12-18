<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use PHPUnit\Framework\TestCase;

/**
 * The pre-push hook for real, in the test container, which has no Go (M0 slice 4): the hook and bin/pre-push let
 * the push go and say why, and the hook never blocks on checks that could not run.
 */
final class PrePushHookTest extends TestCase
{
    public function testWithoutGoBinPrePushSaysSoAndLetsThePushGo(): void
    {
        [$code, $out] = $this->execute([PHP_BINARY, 'bin/pre-push'], ['PATH' => '/usr/local/bin:/usr/bin:/bin']);
        self::assertSame(0, $code, $out);
        self::assertSame("Go checks skipped: go not installed\n", $out);
    }

    public function testTheHookRunsTheChecksAndPassesTheirAnswerOn(): void
    {
        [$code, $out] = $this->execute(['/bin/sh', '.githooks/pre-push'], ['PATH' => dirname(PHP_BINARY) . ':/usr/bin:/bin']);
        self::assertSame(0, $code, $out);
        self::assertSame("Go checks skipped: go not installed\n", $out);
    }

    public function testWithoutPhpTheHookSaysSoAndLetsThePushGo(): void
    {
        [$code, $out] = $this->execute(['/bin/sh', '.githooks/pre-push'], ['PATH' => '/nonexistent']);
        self::assertSame(0, $code, $out);
        self::assertSame("Pre-push checks skipped: php not installed\n", $out);
    }

    public function testChecksThatCrashDoNotBlockThePush(): void
    {
        // A php on the PATH that dies the way a fatal error does (exit 255).
        $dir = sys_get_temp_dir() . '/mailkern-fake-php-' . bin2hex(random_bytes(4));
        mkdir($dir);
        file_put_contents($dir . '/php', "#!/bin/sh\necho 'PHP Fatal error: something'\nexit 255\n");
        chmod($dir . '/php', 0o755);
        try {
            [$code, $out] = $this->execute(['/bin/sh', '.githooks/pre-push'], ['PATH' => $dir . ':/usr/bin:/bin']);
        } finally {
            unlink($dir . '/php');
            rmdir($dir);
        }
        self::assertSame(0, $code, $out);
        self::assertStringContainsString('Pre-push checks could not run (exit 255); the push is not blocked', $out);
    }

    public function testABlockingAnswerOfTheChecksBlocksThePush(): void
    {
        $dir = sys_get_temp_dir() . '/mailkern-fake-php-' . bin2hex(random_bytes(4));
        mkdir($dir);
        file_put_contents($dir . '/php', "#!/bin/sh\necho 'Push blocked by the Go checks above.'\nexit 1\n");
        chmod($dir . '/php', 0o755);
        try {
            [$code, $out] = $this->execute(['/bin/sh', '.githooks/pre-push'], ['PATH' => $dir . ':/usr/bin:/bin']);
        } finally {
            unlink($dir . '/php');
            rmdir($dir);
        }
        self::assertSame(1, $code, $out);
    }

    /**
     * @param list<string> $command
     * @param array<string, string> $env
     * @return array{0: int, 1: string}
     */
    private function execute(array $command, array $env): array
    {
        $process = proc_open($command, [0 => ['pipe', 'r'], 1 => ['pipe', 'w'], 2 => ['redirect', 1]], $pipes, dirname(__DIR__, 2), $env);
        self::assertIsResource($process);
        fclose($pipes[0]);
        $out = (string) stream_get_contents($pipes[1]);
        fclose($pipes[1]);
        return [proc_close($process), $out];
    }
}
