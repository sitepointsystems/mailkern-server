<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use PHPUnit\Framework\TestCase;

/**
 * bin/ses-live-check as the owner runs it, as a process: --dry-run prints the plan and makes no request, and no
 * output or error ever holds the key. Every case here stops before a request (dry run, or a refused flag or key
 * file), so nothing leaves this machine.
 */
final class SesLiveCheckScriptTest extends TestCase
{
    private string $dir;
    private string $key;

    protected function setUp(): void
    {
        $this->dir = sys_get_temp_dir() . '/mailkern-livecheck-bin-' . bin2hex(random_bytes(4));
        mkdir($this->dir, 0o700);
        $this->key = 'mk_' . bin2hex(random_bytes(24));
    }

    protected function tearDown(): void
    {
        foreach ((array) glob($this->dir . '/*') as $file) {
            unlink((string) $file);
        }
        rmdir($this->dir);
    }

    private function keyFile(string $content, int $mode = 0o600): string
    {
        $path = $this->dir . '/api-key';
        file_put_contents($path, $content);
        chmod($path, $mode);

        return $path;
    }

    /**
     * @param list<string> $args
     * @return array{exit: int, out: string, err: string}
     */
    private function script(array $args): array
    {
        $process = proc_open(
            array_merge([PHP_BINARY, dirname(__DIR__, 2) . '/bin/ses-live-check'], $args),
            [0 => ['pipe', 'r'], 1 => ['pipe', 'w'], 2 => ['pipe', 'w']],
            $pipes,
            null,
            ['HOME' => $this->dir, 'PATH' => (string) getenv('PATH')],
        );
        self::assertIsResource($process);
        fclose($pipes[0]);
        $out = (string) stream_get_contents($pipes[1]);
        $err = (string) stream_get_contents($pipes[2]);
        fclose($pipes[1]);
        fclose($pipes[2]);

        return ['exit' => proc_close($process), 'out' => $out, 'err' => $err];
    }

    public function testTheDryRunPrintsEveryRequestWithoutTheKeyAndSendsNothing(): void
    {
        $keyFile = $this->keyFile($this->key . "\n");

        $run = $this->script(['--from=checks@sender.example', '--to=owner.person@example.net', '--key-file=' . $keyFile, '--base-url=https://127.0.0.1:9', '--dry-run']);

        self::assertSame(0, $run['exit'], $run['err']);
        self::assertSame('', $run['err']);
        self::assertStringContainsString('dry run: nothing is sent and no request is made', $run['out']);
        self::assertStringContainsString("API key:   read from $keyFile (found and readable; shown only as mk_****)", $run['out']);
        self::assertSame(4, substr_count($run['out'], 'POST /v1/tenants/{tenant}/messages'));
        self::assertStringContainsString('"to":["success@simulator.amazonses.com"]', $run['out']);
        self::assertStringContainsString('"to":["o***@example.net"]', $run['out']);
        self::assertStringContainsString('GET  /v1/me', $run['out']);
        self::assertStringNotContainsString($this->key, $run['out']);
        self::assertStringNotContainsString('owner.person@example.net', $run['out']);
        self::assertStringNotContainsString('checks@sender.example', $run['out']);
    }

    public function testTheDefaultKeyFileIsInTheHomeDirectory(): void
    {
        mkdir($this->dir . '/.config');
        mkdir($this->dir . '/.config/mailkern');
        file_put_contents($this->dir . '/.config/mailkern/api-key', $this->key);
        chmod($this->dir . '/.config/mailkern/api-key', 0o600);

        $run = $this->script(['--from=checks@sender.example', '--to=owner@example.net', '--dry-run']);

        unlink($this->dir . '/.config/mailkern/api-key');
        rmdir($this->dir . '/.config/mailkern');
        rmdir($this->dir . '/.config');
        self::assertSame(0, $run['exit'], $run['err']);
        self::assertStringContainsString('read from ' . $this->dir . '/.config/mailkern/api-key', $run['out']);
        self::assertStringContainsString('Base URL:  https://app.mailkern.com', $run['out']);
    }

    public function testARefusedKeyFileExitsTwoWithoutShowingTheKey(): void
    {
        $readable = $this->keyFile($this->key, 0o644);
        $run = $this->script(['--from=checks@sender.example', '--to=owner@example.net', '--key-file=' . $readable]);
        self::assertSame(2, $run['exit']);
        self::assertStringContainsString('ses-live-check: The key file ' . $readable . ' can be read by every user on this system', $run['err']);
        self::assertSame('', $run['out']);

        $malformed = $this->keyFile($this->key . ' trailing words');
        $run = $this->script(['--from=checks@sender.example', '--to=owner@example.net', '--key-file=' . $malformed, '--dry-run']);
        self::assertSame(2, $run['exit']);
        self::assertStringContainsString('does not hold one Mailkern API key', $run['err']);
        self::assertStringNotContainsString(substr($this->key, 3, 12), $run['err'] . $run['out']);
    }

    public function testAWrongFlagExitsTwoAndHelpExplainsTheFlags(): void
    {
        $run = $this->script(['--from=checks@sender.example', '--to=owner@example.net', '--key=' . $this->key]);
        self::assertSame(2, $run['exit']);
        self::assertStringContainsString("Unknown argument '--key=mk_****'", $run['err']);
        self::assertStringNotContainsString($this->key, $run['err']);

        $help = $this->script(['--help']);
        self::assertSame(0, $help['exit']);
        self::assertStringContainsString('Usage: php bin/ses-live-check --from=SENDER --to=YOUR_ADDRESS [options]', $help['out']);
        self::assertStringContainsString('--dry-run', $help['out']);
    }
}
