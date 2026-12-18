<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Testing\MailserverImageCheck;
use PHPUnit\Framework\TestCase;

/**
 * The checks of `php bin/test --go-image` (M0 slice 3), with Docker's answers made up. The real run against the
 * real container is `php bin/test --go-image` on a host with Docker; its result is in docs/PROGRESS.md.
 */
final class MailserverImageCheckTest extends TestCase
{
    public function testAContainerAsConfiguredPassesEveryCheck(): void
    {
        $results = MailserverImageCheck::checks('abc123def456', $this->docker($this->inspect()));
        self::assertCount(13, $results);
        foreach ($results as $r) {
            self::assertTrue($r['ok'], $r['name'] . ': ' . $r['detail']);
        }
    }

    /** @return iterable<string, array{0: callable(array<string, mixed>): array<string, mixed>, 1: string}> */
    public static function brokenContainers(): iterable
    {
        yield 'runs as root' => [static function (array $i): array { $i['Config']['User'] = ''; return $i; }, 'it runs as 10001:10001'];
        yield 'writable root filesystem' => [static function (array $i): array { $i['HostConfig']['ReadonlyRootfs'] = false; return $i; }, 'the root filesystem is read-only'];
        yield 'a capability added' => [static function (array $i): array { $i['HostConfig']['CapAdd'] = ['NET_BIND_SERVICE']; return $i; }, 'every capability is dropped, none added'];
        yield 'capabilities kept' => [static function (array $i): array { $i['HostConfig']['CapDrop'] = null; return $i; }, 'every capability is dropped, none added'];
        yield 'may gain privileges' => [static function (array $i): array { $i['HostConfig']['SecurityOpt'] = null; return $i; }, 'it cannot gain privileges'];
        yield 'a published port' => [static function (array $i): array { $i['NetworkSettings']['Ports'] = ['8025/tcp' => [['HostIp' => '0.0.0.0', 'HostPort' => '8025']]]; return $i; }, 'no port is published on the host'];
        yield 'unhealthy' => [static function (array $i): array { $i['State']['Health']['Status'] = 'unhealthy'; return $i; }, "Docker's health check says healthy"];
        yield 'no health check' => [static function (array $i): array { unset($i['State']['Health']); return $i; }, "Docker's health check says healthy"];
        yield 'a shell health check' => [static function (array $i): array { $i['Config']['Healthcheck']['Test'] = ['CMD-SHELL', 'wget -q localhost:8025/healthz']; return $i; }, 'the health check is the binary, not a shell'];
        yield 'stopped' => [static function (array $i): array { $i['State']['Running'] = false; $i['State']['Status'] = 'exited'; return $i; }, 'mk-mail is running'];
    }

    /** @param callable(array<string, mixed>): array<string, mixed> $break */
    #[\PHPUnit\Framework\Attributes\DataProvider('brokenContainers')]
    public function testEachWeakeningIsCaught(callable $break, string $check): void
    {
        $failed = array_column(array_filter(MailserverImageCheck::checks('abc123def456', $this->docker($break($this->inspect()))), static fn (array $r): bool => !$r['ok']), 'name');
        self::assertSame([$check], array_values($failed));
    }

    public function testAShellInTheImageIsCaught(): void
    {
        $docker = $this->docker($this->inspect(), shell: true);
        $failed = array_column(array_filter(MailserverImageCheck::checks('abc123def456', $docker), static fn (array $r): bool => !$r['ok']), 'name');
        self::assertSame(['no shell: `/bin/sh` cannot be started', 'no shell: `sh` cannot be started'], array_values($failed));
    }

    public function testAProcessOfAnotherUserIsCaught(): void
    {
        $docker = $this->docker($this->inspect(), top: "PID UID COMMAND\n4242 10001 /mk-mail serve\n4250 0 /evil\n");
        $failed = array_column(array_filter(MailserverImageCheck::checks('abc123def456', $docker), static fn (array $r): bool => !$r['ok']), 'name');
        self::assertSame(['every process runs as uid 10001'], array_values($failed));
    }

    public function testAContainerThatCannotBeInspectedIsOneFailure(): void
    {
        $results = MailserverImageCheck::checks('abc123def456', static fn (array $c): array => [1, 'Error: No such object']);
        self::assertSame([false], array_column($results, 'ok'));
    }

    public function testTheUidColumnIsFoundByItsHeader(): void
    {
        self::assertSame(['10001'], MailserverImageCheck::uidsFromTop("PID UID COMMAND\n4242 10001 /mk-mail serve\n"));
        self::assertSame(['10001', '0'], MailserverImageCheck::uidsFromTop("UID PID CMD\n10001 1 a\n0 2 b\n"));
        self::assertSame([], MailserverImageCheck::uidsFromTop("PID COMMAND\n1 /mk-mail\n"));
        self::assertSame([], MailserverImageCheck::uidsFromTop(''));
    }

    /** @return array<string, mixed> what `docker inspect` says about the container as compose.local.yml configures it */
    private function inspect(): array
    {
        return [
            'Config' => ['User' => '10001:10001', 'Healthcheck' => ['Test' => ['CMD', '/mk-mail', 'healthcheck']]],
            'State' => ['Running' => true, 'Status' => 'running', 'Health' => ['Status' => 'healthy']],
            'HostConfig' => ['ReadonlyRootfs' => true, 'CapDrop' => ['ALL'], 'CapAdd' => null, 'SecurityOpt' => ['no-new-privileges:true'], 'PortBindings' => []],
            'NetworkSettings' => ['Ports' => ['8025/tcp' => null]],
        ];
    }

    /**
     * @param array<string, mixed> $inspect
     * @return callable(list<string>): array{0: int, 1: string}
     */
    private function docker(array $inspect, bool $shell = false, string $top = "PID UID COMMAND\n4242 10001 /mk-mail serve\n"): callable
    {
        return static function (array $command) use ($inspect, $shell, $top): array {
            $verb = $command[1];
            if ($verb === 'inspect') {
                return [0, (string) json_encode($inspect)];
            }
            if ($verb === 'top') {
                return [0, $top];
            }
            $program = $command[3];
            return match (true) {
                $program === '/mk-mail' => [0, "ok\n"],
                $program === '/mk-admin' => [0, "mk-admin (devel)\n"],
                $shell => [0, ''],
                default => [127, 'exec: "' . $program . '": executable file not found in $PATH'],
            };
        };
    }
}
