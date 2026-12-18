<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use Mailkern\Testing\ClamavImageCheck;
use PHPUnit\Framework\TestCase;
use Symfony\Component\Yaml\Yaml;

/**
 * The virus scanner's container (docs/VIRUS-SCANNING.md, section 6, slice V2):
 * - one image, pinned by tag and digest in docker/clamav/Dockerfile and nowhere else;
 * - in docker-compose.yml hardened, unpublished, limited to 3 GiB, and waited for by no service;
 * - locally clamav-full is that same service, behind a profile of its own, and clamav-e2e is clamd alone with one test
 *   signature on a network with no way out;
 * - clamd's limits fit mk-mail's, and the EICAR test string is in no file.
 * `php bin/test --clamav-image` checks the running containers.
 */
final class ClamavComposeTest extends TestCase
{
    public function testTheImageIsPinnedInOnePlace(): void
    {
        $dockerfile = self::read('docker/clamav/Dockerfile');
        self::assertSame('1.5.5', ClamavImageCheck::pinnedVersion($dockerfile), 'another release is a change of its own, with `php bin/test --clamav-image`');
        self::assertSame(1, preg_match_all('/^FROM /m', $dockerfile));
        self::assertDoesNotMatchRegularExpression('/^(RUN|ADD|USER|CMD)\b/m', $dockerfile, 'our settings and our start only; the rest is the official image');
        self::assertMatchesRegularExpression('/^ENV FRESHCLAM_CHECKS=12$/m', $dockerfile, 'the start passes 1 without it, whatever freshclam.conf says');
        self::assertSame(1, preg_match_all('/^ENTRYPOINT .*$/m', $dockerfile, $entrypoint));
        self::assertSame('ENTRYPOINT ["/usr/local/bin/mailkern-start"]', $entrypoint[0][0]);
        self::assertMatchesRegularExpression('/^COPY --chmod=0755 start\.sh \/usr\/local\/bin\/mailkern-start$/m', $dockerfile);
    }

    /**
     * #1183: the image's /init keeps running when clamd or freshclam dies, so Docker never restarts the container. Our
     * start ends with either daemon; `php bin/test --clamav-image` kills each and sees the container come back.
     */
    public function testTheStartEndsWhenEitherDaemonEnds(): void
    {
        $start = self::read('docker/clamav/start.sh');
        self::assertStringStartsWith("#!/sbin/tini /bin/sh\n", $start, 'tini as process 1 reaps and passes on the stop signal, as with /init');
        self::assertStringNotContainsString("\r", $start);
        foreach (['freshclam --checks="${FRESHCLAM_CHECKS:-1}" --daemon --foreground --stdout --user=clamav', 'clamd --foreground'] as $daemon) {
            self::assertMatchesRegularExpression('/^\t' . preg_quote($daemon, '/') . ' \|\| :\n.*\n\tkill -USR1 \$\$\n\) &$/m', $start, "$daemon ends the start");
        }
        self::assertStringContainsString("trap 'stop 1' USR1", $start, 'a daemon that ended is an exit Docker restarts');
        self::assertStringContainsString("trap 'stop 0' TERM INT", $start, "Docker's stop is a clean end");
        self::assertStringNotContainsString('clamav-milter', $start);
        self::assertStringNotContainsString('tail -f', $start, 'nothing waits forever in place of the daemons');
        foreach (['docker-compose.yml', 'compose.local.yml'] as $file) {
            self::assertStringNotContainsString('image: clamav', self::read($file));
        }
    }

    public function testTheProductionServiceIsHardenedUnpublishedAndHoldsUpNobody(): void
    {
        $compose = self::compose('docker-compose.yml');
        self::assertSame([
            'build' => ['context' => './docker/clamav'],
            'environment' => ['CLAMAV_NO_MILTERD' => 'true'],
            'volumes' => ['clamav-db:/var/lib/clamav'],
            'read_only' => true,
            'tmpfs' => ['/tmp:size=64m', '/run:size=8m', '/run/clamav:size=1m,uid=100,gid=101,mode=0775'],
            'cap_drop' => ['ALL'],
            'cap_add' => ['CHOWN', 'SETUID', 'SETGID', 'DAC_OVERRIDE'],
            'security_opt' => ['no-new-privileges:true'],
            'mem_limit' => '3g',
            'healthcheck' => ['test' => ['CMD-SHELL', 'clamdcheck.sh'], 'interval' => '30s', 'timeout' => '10s', 'retries' => 3, 'start_period' => '360s'],
            'stop_grace_period' => '30s',
            'restart' => 'unless-stopped',
        ], $compose['services']['clamav'], 'no ports, no expose, no setting of a deployment');
        self::assertArrayHasKey('clamav-db', $compose['volumes']);
        foreach ($compose['services'] as $name => $service) {
            self::assertArrayNotHasKey('clamav', (array) ($service['depends_on'] ?? []), "$name must not wait for the scanner (section 5)");
        }
    }

    public function testTheLocalFullScannerIsTheProductionServiceBehindItsOwnProfile(): void
    {
        $production = self::compose('docker-compose.yml')['services']['clamav'];
        $local = self::compose('compose.local.yml');
        $full = $local['services']['clamav-full'];
        self::assertSame(['clamav-full'], $full['profiles'], 'no test starts it');
        unset($full['profiles'], $production['restart']);
        self::assertEquals($production, $full);
        self::assertArrayHasKey('clamav-db', $local['volumes']);
    }

    public function testTheTestScannerDownloadsNothingAndHasNoCapability(): void
    {
        $local = self::compose('compose.local.yml');
        $e2e = $local['services']['clamav-e2e'];
        self::assertSame(['context' => './docker/clamav'], $e2e['build'], 'the image of production');
        self::assertSame(['mailserver'], $e2e['profiles']);
        self::assertSame('100:101', $e2e['user']);
        self::assertTrue($e2e['read_only']);
        self::assertSame(['ALL'], $e2e['cap_drop']);
        self::assertSame(['no-new-privileges:true'], $e2e['security_opt']);
        foreach (['cap_add', 'ports', 'volumes'] as $key) {
            self::assertArrayNotHasKey($key, $e2e);
        }
        self::assertSame(['mail-e2e'], $e2e['networks']);
        self::assertTrue($local['networks']['mail-e2e']['internal'], 'no way out');
        self::assertSame(['/bin/sh', '-c'], $e2e['entrypoint'], 'not the start, which downloads signatures when it finds none');
        self::assertSame(['echo ' . md5(ClamavImageCheck::eicar()) . ':68:Mailkern.Test.EICAR > /var/lib/clamav/mailkern-test.hdb; while :; do clamd --foreground; sleep 20; done'], $e2e['command'], 'clamd alone, back 20 s after the suite stopped it');
        self::assertSame('tcp://clamav-e2e:3310', $local['services']['mk-mail-e2e']['environment']['MK_MAIL_SCAN_ADDR']);
        self::assertSame(['condition' => 'service_healthy'], $local['services']['mailserver-e2e']['depends_on']['clamav-e2e'] ?? null, 'the suite starts it');
    }

    /** V3: mk-mail takes the four settings of section 5 from the deployment, and scans nothing until it is given an address. */
    public function testMkMailTakesTheScannersSettings(): void
    {
        $environment = self::compose('docker-compose.yml')['services']['mk-mail']['environment'];
        foreach (['MK_MAIL_SCAN_ADDR', 'MK_MAIL_SCAN_TIMEOUT', 'MK_MAIL_SCAN_MAX_BYTES', 'MK_MAIL_SCAN_CONCURRENCY'] as $name) {
            self::assertSame('${' . $name . ':-}', $environment[$name] ?? null, "$name is empty unless the deployment sets it");
        }
    }

    public function testClamdAndFreshclamAreSetAsDesigned(): void
    {
        $clamd = self::settings('docker/clamav/clamd.conf');
        self::assertSame('3310', $clamd['TCPSocket']);
        self::assertSame('clamav', $clamd['User']);
        self::assertSame('60M', $clamd['StreamMaxLength'], 'above the 50 MiB message ceiling');
        self::assertGreaterThanOrEqual(4, (int) $clamd['MaxThreads'], 'at least the default of MK_MAIL_SCAN_CONCURRENCY');
        self::assertSame('no', $clamd['AlertEncrypted'], 'decision D23');
        self::assertSame('no', $clamd['AlertExceedsMax'], 'decision D23');
        self::assertSame('yes', $clamd['ConcurrentDatabaseReload'], 'decision D24');
        self::assertArrayNotHasKey('LogFile', $clamd, 'clamd does not start with /dev/stdout as its log file');

        $freshclam = self::settings('docker/clamav/freshclam.conf');
        self::assertSame(['DatabaseMirror' => 'database.clamav.net', 'DatabaseOwner' => 'clamav', 'Checks' => '12', 'NotifyClamd' => '/etc/clamav/clamd.conf'], $freshclam);
    }

    public function testNoFileHoldsTheEicarTestString(): void
    {
        $root = dirname(__DIR__, 2);
        foreach (['bin', 'docker', 'docs', 'mailserver', 'src', 'tests'] as $folder) {
            if (!is_dir("$root/$folder")) {
                continue;
            }
            foreach (new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator("$root/$folder", \FilesystemIterator::SKIP_DOTS)) as $file) {
                if ($file->isFile()) {
                    self::assertFalse(str_contains((string) file_get_contents($file->getPathname()), ClamavImageCheck::eicar()), $file->getPathname() . ' holds the EICAR test string: build it in memory (section 11)');
                }
            }
        }
    }

    /** @return array<string, string> */
    private static function settings(string $file): array
    {
        $settings = [];
        foreach (explode("\n", self::read($file)) as $line) {
            if ($line === '' || $line[0] === '#') {
                continue;
            }
            self::assertSame(1, preg_match('/^([A-Za-z0-9]+) ([^\s#]+)$/', $line, $m), "$file: one name and one value, no comment after it: $line");
            self::assertArrayNotHasKey($m[1], $settings, "$file: {$m[1]} twice");
            $settings[$m[1]] = $m[2];
        }
        return $settings;
    }

    /** @return array<string, mixed> */
    private static function compose(string $file): array
    {
        return (array) Yaml::parseFile(dirname(__DIR__, 2) . '/' . $file, Yaml::PARSE_CUSTOM_TAGS);
    }

    private static function read(string $file): string
    {
        return (string) file_get_contents(dirname(__DIR__, 2) . '/' . $file);
    }
}
