<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Testing\ClamavImageCheck;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

/**
 * The checks of `php bin/test --clamav-image` (docs/VIRUS-SCANNING.md, slice V2), with Docker's and clamd's answers
 * made up. The real run needs Docker on a host; its result is in the document's "V2 as built".
 */
final class ClamavImageCheckTest extends TestCase
{
    private const string TOP = "PID UID COMMAND\n1 0 /sbin/tini /bin/sh /usr/local/bin/mailkern-start\n10 0 /bin/sh /usr/local/bin/mailkern-start\n12 100 freshclam --checks=12 --daemon --foreground --stdout --user=clamav\n13 100 clamd --foreground\n";
    private const string E2E_TOP = "PID UID COMMAND\n1 100 /bin/sh -c echo x; while :; do clamd --foreground; sleep 20; done\n13 100 clamd --foreground\n";
    private const array ANSWERS =['PING' => 'PONG', 'VERSION' => 'ClamAV 1.5.5/28210/Sun Dec 13 06:26:32 2026', 'clean' => 'stream: OK', 'eicar' => 'stream: Eicar-Test-Signature FOUND'];

    public function testTheProductionServiceAsConfiguredPassesEveryCheck(): void
    {
        $results = ClamavImageCheck::production('abc', '1.5.5', self::docker(self::container(), self::TOP, self::ANSWERS));
        self::assertCount(13, $results);
        self::assertSame([], self::failed($results));
    }

    public function testTheE2eServiceAsConfiguredPassesEveryCheck(): void
    {
        $inspect = self::container();
        $inspect['HostConfig']['CapAdd'] = null;
        $answers = ['VERSION' => 'ClamAV 1.5.5', 'eicar' => 'stream: Mailkern.Test.EICAR.UNOFFICIAL FOUND'] + self::ANSWERS;
        $results = ClamavImageCheck::e2e('abc', '1.5.5', self::docker($inspect, self::E2E_TOP, $answers));
        self::assertCount(10, $results);
        self::assertSame([], self::failed($results));

        foreach ([self::E2E_TOP . "14 100 freshclam --daemon\n", str_replace('1 100', '1 0', self::E2E_TOP), "PID UID COMMAND\n1 100 /bin/sh -c x\n"] as $top) {
            self::assertSame(['clamav-e2e: its shell and clamd are the only processes, as uid 100'], self::failed(ClamavImageCheck::e2e('abc', '1.5.5', self::docker($inspect, $top, $answers))));
        }
    }

    public function testAFullScannerInPlaceOfTheTestOneIsCaught(): void
    {
        $failed = self::failed(ClamavImageCheck::e2e('abc', '1.5.5', self::docker(self::container(), self::TOP, self::ANSWERS)));
        self::assertSame(['clamav-e2e: every capability is dropped, none added', 'clamav-e2e: its shell and clamd are the only processes, as uid 100', 'clamav-e2e: the EICAR test string is found'], $failed);
    }

    /** @return iterable<string, array{0: array<string, mixed>, 1: string}> */
    public static function weakContainers(): iterable
    {
        yield 'one more capability' => [['HostConfig' => ['CapAdd' => ['CHOWN', 'SETUID', 'SETGID', 'DAC_OVERRIDE', 'FOWNER']]], 'clamav: exactly the capabilities its start needs'];
        yield 'one capability fewer' => [['HostConfig' => ['CapAdd' => ['CHOWN', 'SETUID', 'SETGID']]], 'clamav: exactly the capabilities its start needs'];
        yield 'nothing dropped' => [['HostConfig' => ['CapDrop' => null]], 'clamav: exactly the capabilities its start needs'];
        yield 'a writable root' => [['HostConfig' => ['ReadonlyRootfs' => false]], 'clamav: the root filesystem is read-only'];
        yield 'may gain privileges' => [['HostConfig' => ['SecurityOpt' => null]], 'clamav: it cannot gain privileges'];
        yield 'no memory limit' => [['HostConfig' => ['Memory' => 0]], 'clamav: the memory limit is 3 GiB'];
        yield 'a published port' => [['HostConfig' => ['PortBindings' => ['3310/tcp' => [['HostIp' => '', 'HostPort' => '3310']]]]], 'clamav: no port is published on the host'];
        yield 'unhealthy' => [['State' => ['Health' => ['Status' => 'unhealthy']]], "clamav: Docker's health check says healthy"];
    }

    /** @param array<string, mixed> $change */
    #[DataProvider('weakContainers')]
    public function testEachWeakeningIsCaught(array $change, string $check): void
    {
        self::assertSame([$check], self::failed(ClamavImageCheck::production('abc', '1.5.5', self::docker(self::container($change), self::TOP, self::ANSWERS))));
    }

    /** @return iterable<string, array{0: string, 1: string}> */
    public static function wrongProcesses(): iterable
    {
        yield 'freshclam ended at its start' => [(string) preg_replace('/^12 .*\n/m', '', self::TOP), 'clamav: `freshclam --checks=12` runs as uid 100'];
        yield 'freshclam checks once a day' => [str_replace('--checks=12', '--checks=1', self::TOP), 'clamav: `freshclam --checks=12` runs as uid 100'];
        yield 'clamd as root' => [str_replace('13 100', '13 0', self::TOP), 'clamav: `clamd --foreground` runs as uid 100'];
        yield 'the milter' => [self::TOP . "14 100 clamav-milter\n", 'clamav: no milter runs'];
    }

    #[DataProvider('wrongProcesses')]
    public function testAWrongProcessIsCaught(string $top, string $check): void
    {
        self::assertSame([$check], self::failed(ClamavImageCheck::production('abc', '1.5.5', self::docker(self::container(), $top, self::ANSWERS))));
    }

    /** @return iterable<string, array{0: string, 1: string, 2: string}> */
    public static function wrongAnswers(): iterable
    {
        yield 'no PONG' => ['PING', '', 'clamav: clamd answers PING'];
        yield 'another release' => ['VERSION', 'ClamAV 1.4.3/28210/Sun Dec 13 06:26:32 2026', 'clamav: clamd answers VERSION with the pinned release'];
        yield 'no official signatures' => ['VERSION', 'ClamAV 1.5.5', 'clamav: clamd answers VERSION with the pinned release'];
        yield 'a false alarm' => ['clean', 'stream: Something FOUND', 'clamav: a clean stream is clean'];
        yield 'EICAR missed' => ['eicar', 'stream: OK', 'clamav: the EICAR test string is found'];
    }

    #[DataProvider('wrongAnswers')]
    public function testAWrongAnswerIsCaught(string $question, string $answer, string $check): void
    {
        self::assertSame([$check], self::failed(ClamavImageCheck::production('abc', '1.5.5', self::docker(self::container(), self::TOP, [$question => $answer] + self::ANSWERS))));
    }

    public function testAContainerThatCannotBeInspectedIsOneFailure(): void
    {
        $gone = static fn (array $command, string $stdin): array => [1, 'Error: No such object'];
        self::assertCount(1, self::failed(ClamavImageCheck::production('abc', '1.5.5', $gone)));
        self::assertCount(1, self::failed(ClamavImageCheck::e2e('abc', '1.5.5', $gone)));
    }

    public function testAKilledDaemonBringsTheContainerBackHealthy(): void
    {
        $commands = [];
        $slept = 0;
        $docker = self::restarting([[0, 'healthy'], [0, 'unhealthy'], [1, 'starting'], [1, 'healthy']], self::TOP, $commands);
        $result = ClamavImageCheck::restartsAfterKilling('clamd', 'abc', 300, $docker, static function (int $s) use (&$slept): void {
            $slept += $s;
        });
        self::assertSame(['name' => 'clamav: with clamd killed, Docker restarts the container and it is healthy again within 300 s', 'ok' => true, 'detail' => 'restarted, healthy after about 4 s'], $result);
        self::assertSame(4, $slept);
        self::assertContains(['docker', 'exec', '--user', '100:101', 'abc', 'pkill', '-KILL', '-x', 'clamd'], $commands, 'as clamav, the only user it may kill');
    }

    public function testAContainerThatIsNotRestartedFailsAfterItsTime(): void
    {
        $commands = [];
        $slept = 0;
        $result = ClamavImageCheck::restartsAfterKilling('clamd', 'abc', 10, self::restarting([[0, 'healthy'], [0, 'unhealthy']], self::TOP, $commands), static function (int $s) use (&$slept): void {
            $slept += $s;
        });
        self::assertFalse($result['ok']);
        self::assertSame('restarts 0, running, unhealthy', $result['detail'], 'what the image\'s /init did: up, unhealthy, never restarted');
        self::assertSame(10, $slept);
    }

    public function testARestartWithoutBothDaemonsFails(): void
    {
        $commands = [];
        $top = (string) preg_replace('/^12 .*\n/m', '', self::TOP);
        $result = ClamavImageCheck::restartsAfterKilling('freshclam', 'abc', 10, self::restarting([[3, 'healthy'], [4, 'healthy']], $top, $commands), static function (int $s): void {
        });
        self::assertFalse($result['ok']);
        self::assertStringStartsWith('restarted, but not both daemons run', $result['detail']);
    }

    public function testAKillThatFailsOrAContainerThatIsGoneFails(): void
    {
        $noSleep = static function (int $s): void {
        };
        $inspect = json_encode(['RestartCount' => 0, 'State' => ['Running' => true]], JSON_THROW_ON_ERROR);
        $refused = static fn (array $command, string $stdin): array => $command[1] === 'inspect' ? [0, $inspect] : [1, 'operation not permitted'];
        self::assertSame('pkill clamd failed: operation not permitted', ClamavImageCheck::restartsAfterKilling('clamd', 'abc', 10, $refused, $noSleep)['detail']);
        $gone = static fn (array $command, string $stdin): array => [1, 'Error: No such object'];
        self::assertSame('docker inspect failed', ClamavImageCheck::restartsAfterKilling('clamd', 'abc', 10, $gone, $noSleep)['detail']);
    }

    public function testTheStreamIsFramedAsClamdReadsIt(): void
    {
        self::assertSame("zINSTREAM\0\0\0\0\x03abc\0\0\0\0", ClamavImageCheck::instream('abc'));
        self::assertSame('44d88612fea8a8f36de82e1278abb02f', md5(ClamavImageCheck::eicar()), 'the EICAR file, whose hash clamav-e2e knows');
        self::assertSame(68, strlen(ClamavImageCheck::eicar()));
    }

    public function testThePinnedVersionNeedsATagAndADigest(): void
    {
        $digest = '@sha256:' . str_repeat('0', 64);
        self::assertSame('1.5.5', ClamavImageCheck::pinnedVersion("# a comment\nFROM clamav/clamav:1.5.5$digest\n"));
        self::assertNull(ClamavImageCheck::pinnedVersion("FROM clamav/clamav:1.5.5\n"));
        self::assertNull(ClamavImageCheck::pinnedVersion("FROM clamav/clamav:stable$digest\n"));
    }

    /**
     * What `docker inspect` says of the service as configured, with whole values of HostConfig or State replaced.
     *
     * @param array<string, mixed> $change
     * @return array<string, mixed>
     */
    private static function container(array $change = []): array
    {
        return [
            'State' => ($change['State'] ?? []) + ['Running' => true, 'Health' => ['Status' => 'healthy']],
            'HostConfig' => ($change['HostConfig'] ?? []) + [
                'CapDrop' => ['ALL'], 'CapAdd' => ['CAP_CHOWN', 'CAP_DAC_OVERRIDE', 'CAP_SETGID', 'CAP_SETUID'], 'ReadonlyRootfs' => true,
                'SecurityOpt' => ['no-new-privileges:true'], 'Memory' => 3221225472, 'PortBindings' => [],
            ],
            'NetworkSettings' => ['Ports' => []],
        ];
    }

    /**
     * @param array<string, mixed> $inspect
     * @param array<string, string> $answers
     * @return callable(list<string>, string): array{0: int, 1: string}
     */
    private static function docker(array $inspect, string $top, array $answers): callable
    {
        return static fn (array $command, string $stdin): array => match ($command[1]) {
            'inspect' => [0, json_encode($inspect, JSON_THROW_ON_ERROR) . "\n"],
            'top' => [0, $top],
            default => [0, $answers[match (true) {
                $stdin === "zPING\0" => 'PING',
                $stdin === "zVERSION\0" => 'VERSION',
                str_contains($stdin, ClamavImageCheck::eicar()) => 'eicar',
                default => 'clean',
            }] . "\0"],
        };
    }

    /**
     * Docker for a container whose `docker inspect` goes through $states, one per call, staying at the last.
     *
     * @param list<array{0: int, 1: string}> $states the restart count and the health
     * @param list<list<string>> $commands every command, in order
     * @return callable(list<string>, string): array{0: int, 1: string}
     */
    private static function restarting(array $states, string $top, array &$commands): callable
    {
        return static function (array $command, string $stdin) use (&$states, $top, &$commands): array {
            $commands[] = $command;
            if ($command[1] === 'inspect') {
                [$count, $health] = count($states) > 1 ? array_shift($states) : $states[0];
                return [0, json_encode(['RestartCount' => $count, 'State' => ['Running' => true, 'Health' => ['Status' => $health]]], JSON_THROW_ON_ERROR)];
            }
            return $command[1] === 'top' ? [0, $top] : [0, ''];
        };
    }

    /**
     * @param list<array{name: string, ok: bool, detail: string}> $results
     * @return list<string>
     */
    private static function failed(array $results): array
    {
        return array_values(array_column(array_filter($results, static fn (array $r): bool => !$r['ok']), 'name'));
    }
}
