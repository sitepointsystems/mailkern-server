<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Testing\TestProject;
use PHPUnit\Framework\TestCase;

final class TestProjectTest extends TestCase
{
    private const int NOW = 1_800_000_000;

    public function testANameIsThePrefixAndEightHexCharacters(): void
    {
        $name = TestProject::newName();
        self::assertMatchesRegularExpression('/^mailkern-test-[0-9a-f]{8}$/', $name);
        self::assertSame(22, strlen($name));
    }

    public function testTwoCallsGiveDifferentNames(): void
    {
        self::assertNotSame(TestProject::newName(), TestProject::newName());
    }

    public function testTheNameComesFromFourRandomBytes(): void
    {
        $asked = [];
        $name = TestProject::newName(function (int $n) use (&$asked): string {
            $asked[] = $n;
            return "\x0a\xbc\x00\xff";
        });
        self::assertSame('mailkern-test-0abc00ff', $name);
        self::assertSame([4], $asked);
    }

    public function testAProjectIsStaleOnlyWhenEveryContainerIsOlderThanThirtyMinutes(): void
    {
        $old = self::NOW - 1801;
        $stale = TestProject::staleProjects([
            ['project' => 'mailkern-test-aaaaaaaa', 'service' => 'mariadb', 'state' => 'running', 'created' => $old],
            ['project' => 'mailkern-test-aaaaaaaa', 'service' => 'redis', 'state' => 'running', 'created' => $old],
            ['project' => 'mailkern-test-bbbbbbbb', 'service' => 'mariadb', 'state' => 'running', 'created' => $old],
            ['project' => 'mailkern-test-bbbbbbbb', 'service' => 'redis', 'state' => 'running', 'created' => self::NOW - 60],
            ['project' => 'mailkern-test-cccccccc', 'service' => 'mariadb', 'state' => 'exited', 'created' => self::NOW - 1800],
        ], self::NOW);
        self::assertSame(['mailkern-test-aaaaaaaa'], $stale);
    }

    public function testARunningTestsContainerKeepsItsProjectHoweverOld(): void
    {
        $old = self::NOW - 7200;
        $stale = TestProject::staleProjects([
            ['project' => 'mailkern-test-aaaaaaaa', 'service' => 'mariadb', 'state' => 'running', 'created' => $old],
            ['project' => 'mailkern-test-aaaaaaaa', 'service' => 'tests', 'state' => 'running', 'created' => $old],
            ['project' => 'mailkern-test-bbbbbbbb', 'service' => 'tests', 'state' => 'exited', 'created' => $old],
        ], self::NOW);
        self::assertSame(['mailkern-test-bbbbbbbb'], $stale);
    }

    public function testTheMailServerSuiteGoesToItsOwnServiceUnderItsName(): void
    {
        // M2.8: Haraka's e2e suite and its service are gone; its SMTP intake tests run in the mail server's suite
        self::assertSame(['tests'], TestProject::service(['--testsuite', 'e2e']));
        self::assertSame(['--use-aliases', 'mailserver-e2e'], TestProject::service(['--testsuite', 'mailserver-e2e']));
        self::assertSame(['--use-aliases', 'mailserver-e2e'], TestProject::service(['--filter', 'ReadBack', '--testsuite=mailserver-e2e']));
        self::assertSame(['tests'], TestProject::service([]));
        self::assertSame(['tests'], TestProject::service(['--testsuite', 'unit']));
        self::assertSame(['tests'], TestProject::service(['--filter', 'mailserver-e2e']));
        self::assertSame(['tests'], TestProject::service(['--testsuite']));
    }

    public function testARunningMailserverE2eContainerKeepsItsProject(): void
    {
        $old = self::NOW - 7200;
        $stale = TestProject::staleProjects([
            ['project' => 'mailkern-test-eeeeeeee', 'service' => 'mk-mail-e2e', 'state' => 'running', 'created' => $old],
            ['project' => 'mailkern-test-eeeeeeee', 'service' => 'mailserver-e2e', 'state' => 'running', 'created' => $old],
            ['project' => 'mailkern-test-ffffffff', 'service' => 'mailserver-e2e', 'state' => 'exited', 'created' => $old],
        ], self::NOW);
        self::assertSame(['mailkern-test-ffffffff'], $stale);
    }

    public function testOtherProjectsAreNeverTouched(): void
    {
        $old = self::NOW - 86400;
        $stale = TestProject::staleProjects([
            ['project' => 'mailkern-test', 'service' => 'mariadb', 'state' => 'exited', 'created' => $old],
            ['project' => 'mailkern-local', 'service' => 'mariadb', 'state' => 'exited', 'created' => $old],
            ['project' => 'mailkern', 'service' => 'web', 'state' => 'exited', 'created' => $old],
            ['project' => 'other-mailkern-test-aaaaaaaa', 'service' => 'db', 'state' => 'exited', 'created' => $old],
            ['project' => '', 'service' => '', 'state' => 'exited', 'created' => $old],
        ], self::NOW);
        self::assertSame([], $stale);
    }

    public function testAProofsLeftoversGoByAgeAloneAndNeverTouchTestRuns(): void
    {
        self::assertMatchesRegularExpression('/^mailkern-proof-[0-9a-f]{8}$/', TestProject::newName(prefix: TestProject::PROOF_PREFIX));
        self::assertLessThan(TestProject::STALE_AFTER_SECONDS, TestProject::PROOF_LIMIT_SECONDS, 'A live proof is stopped before it could look like a leftover.');
        $old = self::NOW - 1801;
        $containers = [
            // A crashed proof: its web server still runs, and would for ever.
            ['project' => 'mailkern-proof-aaaaaaaa', 'service' => 'tests', 'state' => 'running', 'created' => $old],
            ['project' => 'mailkern-proof-aaaaaaaa', 'service' => 'mariadb', 'state' => 'running', 'created' => $old],
            // A proof running now.
            ['project' => 'mailkern-proof-bbbbbbbb', 'service' => 'tests', 'state' => 'running', 'created' => self::NOW - 300],
            // A test run, however old, and the proof stack of before this rule.
            ['project' => 'mailkern-test-cccccccc', 'service' => 'mariadb', 'state' => 'exited', 'created' => $old],
            ['project' => 'mailkern-proof', 'service' => 'mariadb', 'state' => 'exited', 'created' => $old],
        ];
        self::assertSame(['mailkern-proof-aaaaaaaa'], TestProject::staleProjects($containers, self::NOW, TestProject::PROOF_PREFIX));
        self::assertSame(['mailkern-test-cccccccc'], TestProject::staleProjects($containers, self::NOW), 'bin/test still spares a running tests container and never takes a proof.');
        self::assertSame(['mailkern-proof-dddddddd_mariadb-data'], TestProject::staleVolumes([
            ['name' => 'mailkern-proof-dddddddd_mariadb-data', 'project' => 'mailkern-proof-dddddddd', 'created' => self::NOW - 3600],
            ['name' => 'mailkern-test-eeeeeeee_mariadb-data', 'project' => 'mailkern-test-eeeeeeee', 'created' => self::NOW - 3600],
        ], [], self::NOW, TestProject::PROOF_PREFIX));
    }

    public function testLeftoverVolumesNeedThePrefixNoContainersAndAge(): void
    {
        $old = self::NOW - 3600;
        $stale = TestProject::staleVolumes([
            ['name' => 'mailkern-test-aaaaaaaa_mariadb-data', 'project' => 'mailkern-test-aaaaaaaa', 'created' => $old],
            ['name' => 'mailkern-test-bbbbbbbb_mariadb-data', 'project' => 'mailkern-test-bbbbbbbb', 'created' => $old],
            ['name' => 'mailkern-test-cccccccc_mariadb-data', 'project' => 'mailkern-test-cccccccc', 'created' => self::NOW - 10],
            ['name' => 'mailkern-test_mariadb-data', 'project' => 'mailkern-test', 'created' => $old],
            ['name' => 'mailkern-local_mariadb-data', 'project' => 'mailkern-local', 'created' => $old],
        ], ['mailkern-test-bbbbbbbb'], self::NOW);
        self::assertSame(['mailkern-test-aaaaaaaa_mariadb-data'], $stale);
    }

    public function testAnOldUnusedNetworkGoes(): void
    {
        self::assertSame(['id1' => 'mailkern-test-aaaaaaaa_default'], TestProject::staleNetworks([self::network()], ['mailkern-test-bbbbbbbb'], self::NOW));
    }

    public function testANetworkWithARunningOrStoppedContainerOfItsProjectStays(): void
    {
        // bin/test takes the projects from `docker ps --all`, so a stopped container counts like a running one.
        self::assertSame([], TestProject::staleNetworks([self::network()], ['mailkern-test-aaaaaaaa'], self::NOW));
    }

    public function testANetworkAContainerFromElsewhereUsesStays(): void
    {
        self::assertSame([], TestProject::staleNetworks([self::network(['attached' => 1])], [], self::NOW));
    }

    public function testAYoungNetworkStays(): void
    {
        self::assertSame([], TestProject::staleNetworks([
            self::network(['created' => self::NOW - 10]),
            self::network(['id' => 'id2', 'created' => self::NOW - 1800]),
        ], [], self::NOW));
    }

    public function testANetworkOfAnotherPrefixStays(): void
    {
        $others = [];
        foreach (['mailkern-test', 'mailkern-demo', 'mailkern', 'other-mailkern-test-aaaaaaaa', ''] as $i => $project) {
            $others[] = self::network(['id' => "other$i", 'name' => $project . '_default', 'project' => $project]);
        }
        $proof = self::network(['id' => 'proof', 'name' => 'mailkern-proof-cccccccc_default', 'project' => 'mailkern-proof-cccccccc']);
        self::assertSame([], TestProject::staleNetworks([...$others, $proof], [], self::NOW));
        self::assertSame(['proof' => 'mailkern-proof-cccccccc_default'], TestProject::staleNetworks([...$others, $proof, self::network()], [], self::NOW, TestProject::PROOF_PREFIX));
    }

    /**
     * An old network nothing uses, with what a test changes about it.
     *
     * @param array<string, string|int> $with
     * @return array{id: string, name: string, project: string, created: int, attached: int}
     */
    private static function network(array $with = []): array
    {
        return array_merge(['id' => 'id1', 'name' => 'mailkern-test-aaaaaaaa_default', 'project' => 'mailkern-test-aaaaaaaa', 'created' => self::NOW - 1801, 'attached' => 0], $with);
    }

    public function testAFullNetworkPoolIsToldApartFromARealFailure(): void
    {
        $full = "failed to create network mailkern-test-28934967_default: Error response from daemon: all predefined address pools have been fully subnetted\n";
        self::assertTrue(TestProject::noNetworkLeft($full));
        self::assertFalse(TestProject::noNetworkLeft($full . "MAILKERN-TESTS: status=failed tests=3 assertions=4 reason=phpunit-exit-1\n"));
        self::assertFalse(TestProject::noNetworkLeft("Cannot connect to the Docker daemon\n"));
        self::assertFalse(TestProject::noNetworkLeft(''));
    }

    public function testDockerTimeStampsAreRead(): void
    {
        self::assertSame(gmmktime(14, 55, 13, 12, 3, 2026), TestProject::parseDockerTime('2026-12-03 15:55:13 +0100 CET'));
        self::assertSame(gmmktime(13, 21, 4, 10, 15, 2026), TestProject::parseDockerTime('2026-10-15 15:21:04 +0200 CEST'));
        self::assertSame(gmmktime(14, 55, 13, 12, 3, 2026), TestProject::parseDockerTime('2026-12-03T14:55:13Z'));
        self::assertSame(gmmktime(14, 55, 13, 12, 3, 2026), TestProject::parseDockerTime('2026-12-03T15:55:13+01:00'));
        self::assertSame(gmmktime(14, 55, 13, 12, 3, 2026), TestProject::parseDockerTime('2026-12-03 14:55:13.147585527 +0000 UTC'), 'docker network inspect');
        self::assertNull(TestProject::parseDockerTime('not a time'));
        self::assertNull(TestProject::parseDockerTime(''));
    }
}
