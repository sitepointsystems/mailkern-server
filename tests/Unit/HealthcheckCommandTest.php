<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Health\Heartbeat;
use Mailkern\Health\TcpProbe;
use PHPUnit\Framework\TestCase;

/** The container health checks: bin/healthcheck run as the containers run it. */
final class HealthcheckCommandTest extends TestCase
{
    /** @var resource|null */
    private $server = null;

    protected function tearDown(): void
    {
        if (is_resource($this->server)) {
            fclose($this->server);
        }
    }

    public function testTheTcpCheckPassesWhileSomethingListens(): void
    {
        $port = $this->listen();
        [$exit, $out] = $this->runCommand(['tcp', "127.0.0.1:$port"]);
        self::assertSame(0, $exit, $out);
        self::assertStringStartsWith('healthy', $out);
    }

    public function testTheTcpCheckFailsWhenTheProcessStoppedListening(): void
    {
        $port = $this->listen();
        fclose($this->server);
        $this->server = null;
        [$exit, $out] = $this->runCommand(['tcp', "127.0.0.1:$port"]);
        self::assertSame(1, $exit, $out);
        self::assertStringStartsWith("unhealthy: nothing accepts connections on 127.0.0.1:$port", $out);
    }

    public function testEveryTargetMustAcceptForTheWebCheckToPass(): void
    {
        $open = $this->listen();
        $closed = $this->closedPort();
        [$exit] = $this->runCommand(['tcp', "127.0.0.1:$open", "127.0.0.1:$closed"]);
        self::assertSame(1, $exit);
    }

    public function testTheHeartbeatCheckFollowsTheFileAge(): void
    {
        $heartbeat = Heartbeat::forRole('unittest');
        $heartbeat->beat(time());
        self::assertSame(0, $this->runCommand(['heartbeat', 'unittest', '60'])[0]);
        $heartbeat->beat(time() - 61);
        self::assertSame(1, $this->runCommand(['heartbeat', 'unittest', '60'])[0]);
        self::assertSame(1, $this->runCommand(['heartbeat', 'neverwritten', '60'])[0]);
    }

    public function testBadUsageExitsWithTwo(): void
    {
        self::assertSame(2, $this->runCommand([])[0]);
        self::assertSame(2, $this->runCommand(['tcp', 'no-port-here'])[0]);
    }

    public function testTheProbeNeedsNoSocketsExtension(): void
    {
        $source = (string) file_get_contents(dirname(__DIR__, 2) . '/src/Health/TcpProbe.php') . file_get_contents(dirname(__DIR__, 2) . '/bin/healthcheck');
        self::assertDoesNotMatchRegularExpression('/\bsocket_(create|connect)\s*\(/', $source);
        [$host, $port] = TcpProbe::parseTarget('127.0.0.1:9000');
        self::assertSame(['127.0.0.1', 9000], [$host, $port]);
    }

    private function listen(): int
    {
        $server = stream_socket_server('tcp://127.0.0.1:0', $errno, $errstr);
        self::assertNotFalse($server, $errstr);
        $this->server = $server;
        $name = (string) stream_socket_get_name($server, false);
        return (int) substr($name, strrpos($name, ':') + 1);
    }

    private function closedPort(): int
    {
        $server = stream_socket_server('tcp://127.0.0.1:0');
        self::assertNotFalse($server);
        $name = (string) stream_socket_get_name($server, false);
        fclose($server);
        return (int) substr($name, strrpos($name, ':') + 1);
    }

    /** @param list<string> $args @return array{0: int, 1: string} */
    private function runCommand(array $args): array
    {
        $process = proc_open(array_merge([PHP_BINARY, dirname(__DIR__, 2) . '/bin/healthcheck'], $args), [1 => ['pipe', 'w'], 2 => ['pipe', 'w']], $pipes);
        self::assertIsResource($process);
        $out = (string) stream_get_contents($pipes[1]);
        fclose($pipes[1]);
        fclose($pipes[2]);
        return [proc_close($process), $out];
    }
}
