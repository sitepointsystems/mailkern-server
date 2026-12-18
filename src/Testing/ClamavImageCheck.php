<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Testing;

/**
 * What `php bin/test --clamav-image` checks on the two running ClamAV containers (docs/VIRUS-SCANNING.md, slice V2):
 * the clamav service of docker-compose.yml, started without a network, and clamav-e2e of compose.local.yml. Loaded by
 * path from bin/test, after MailserverImageCheck.php, so it uses nothing but PHP itself.
 *
 * Docker is reached through the $docker callable, which runs a command with the given bytes on its stdin and returns
 * its exit code and output, so the checks can be tested without Docker. clamd is asked inside the container, with the
 * image's own nc, because no port is published.
 */
final class ClamavImageCheck
{
    /** The clamav user of the image. */
    public const string UID = '100';
    /** The capabilities the start needs, and no other (docker-compose.yml says what each is for). */
    public const array CAPABILITIES = ['CHOWN', 'DAC_OVERRIDE', 'SETGID', 'SETUID'];
    public const int MEMORY = 3 * 1024 ** 3;

    /** The signature of clamav-e2e; clamd adds UNOFFICIAL to every name that is not ClamAV's own. */
    public const string TEST_SIGNATURE = 'Mailkern.Test.EICAR.UNOFFICIAL';
    public const string FULL_SIGNATURE = 'Eicar-Test-Signature';

    /**
     * The EICAR test string, backwards: virus scanners on a developer's PC quarantine a file that holds it (section 11).
     */
    private const string RACIE = '*H+H$!ELIF-TSET-SURIVITNA-DRADNATS-RACIE$}7)CC7)^P(45XZP\4[PA@%P!O5X';

    /**
     * The production service: our start (docker/clamav/start.sh) as root with four capabilities, clamd and freshclam as
     * clamav.
     *
     * @param callable(list<string>, string): array{0: int, 1: string} $docker
     * @return list<array{name: string, ok: bool, detail: string}>
     */
    public static function production(string $container, string $version, callable $docker): array
    {
        $inspect = self::inspect($container, $docker);
        if ($inspect === null) {
            return [self::result('clamav: the container can be inspected', false, 'docker inspect failed')];
        }
        $host = is_array($inspect['HostConfig'] ?? null) ? $inspect['HostConfig'] : [];
        $added = self::capabilities($host['CapAdd'] ?? null);
        $results = self::common('clamav', $inspect);
        $results[] = self::result('clamav: exactly the capabilities its start needs', self::capabilities($host['CapDrop'] ?? null) === ['ALL'] && $added === self::CAPABILITIES,
            'drop ' . implode(',', self::capabilities($host['CapDrop'] ?? null)) . '; add ' . implode(',', $added));
        $results[] = self::result('clamav: the memory limit is 3 GiB', ($host['Memory'] ?? null) === self::MEMORY, var_export($host['Memory'] ?? null, true));

        // Both daemons, not only clamd: without DAC_OVERRIDE freshclam ends at its start while clamd stays healthy.
        $processes = self::processes($container, $docker);
        foreach (['clamd' => 'clamd --foreground', 'freshclam' => 'freshclam --checks=12 '] as $name => $starts) {
            $uids = array_column(array_filter($processes, static fn (array $p): bool => str_starts_with($p['args'], $starts)), 'uid');
            $results[] = self::result("clamav: `" . trim($starts) . '` runs as uid ' . self::UID, $uids === [self::UID], $uids === [] ? "no such $name process" : 'uid ' . implode(', ', $uids));
        }
        $milter = array_filter($processes, static fn (array $p): bool => str_contains($p['args'], 'clamav-milter'));
        $results[] = self::result('clamav: no milter runs', $processes !== [] && $milter === [], count($processes) . ' processes');

        return array_merge($results, self::answers('clamav', $container, '/^ClamAV ' . preg_quote($version, '/') . '\/\d+\/\S.*$/', self::FULL_SIGNATURE, $docker));
    }

    /**
     * The production service again after one of its daemons is killed, as running out of memory would (#1183): our start
     * ends with it, Docker's restart policy starts the container again, and it is healthy with both daemons. Run after
     * production(); $sleep waits the given seconds (a test passes one that only counts).
     *
     * @param callable(list<string>, string): array{0: int, 1: string} $docker
     * @param callable(int): void $sleep
     * @return array{name: string, ok: bool, detail: string}
     */
    public static function restartsAfterKilling(string $daemon, string $container, int $seconds, callable $docker, callable $sleep): array
    {
        $name = "clamav: with $daemon killed, Docker restarts the container and it is healthy again within $seconds s";
        $before = self::inspect($container, $docker)['RestartCount'] ?? null;
        if (!is_int($before)) {
            return self::result($name, false, 'docker inspect failed');
        }
        // As clamav, whom the daemons run as: the container's capabilities have no KILL for another user's process.
        [$code, $out] = $docker(['docker', 'exec', '--user', self::UID . ':101', $container, 'pkill', '-KILL', '-x', $daemon], '');
        if ($code !== 0) {
            return self::result($name, false, "pkill $daemon failed: " . self::clip($out));
        }
        $seen = 'never inspected';
        for ($waited = 0; ; $waited += 2) {
            $inspect = self::inspect($container, $docker) ?? [];
            $state = is_array($inspect['State'] ?? null) ? $inspect['State'] : [];
            $health = is_array($state['Health'] ?? null) ? (string) ($state['Health']['Status'] ?? '') : 'no health check';
            $count = $inspect['RestartCount'] ?? null;
            $seen = 'restarts ' . var_export($count, true) . ', ' . (($state['Running'] ?? false) === true ? 'running' : 'not running') . ", $health";
            if (is_int($count) && $count > $before && ($state['Running'] ?? false) === true && $health === 'healthy') {
                $args = array_column(self::processes($container, $docker), 'args');
                $both = array_filter(['clamd --foreground', 'freshclam --checks=12 '], static fn (string $starts): bool => array_filter($args, static fn (string $a): bool => str_starts_with($a, $starts)) !== []);
                return self::result($name, count($both) === 2, count($both) === 2 ? "restarted, healthy after about $waited s" : 'restarted, but not both daemons run: ' . implode('; ', $args));
            }
            if ($waited >= $seconds) {
                return self::result($name, false, $seen);
            }
            $sleep(2);
        }
    }

    /**
     * clamav-e2e: clamd alone, as clamav from the start, with the one test signature.
     *
     * @param callable(list<string>, string): array{0: int, 1: string} $docker
     * @return list<array{name: string, ok: bool, detail: string}>
     */
    public static function e2e(string $container, string $version, callable $docker): array
    {
        $inspect = self::inspect($container, $docker);
        if ($inspect === null) {
            return [self::result('clamav-e2e: the container can be inspected', false, 'docker inspect failed')];
        }
        $host = is_array($inspect['HostConfig'] ?? null) ? $inspect['HostConfig'] : [];
        $added = self::capabilities($host['CapAdd'] ?? null);
        $results = self::common('clamav-e2e', $inspect);
        $results[] = self::result('clamav-e2e: every capability is dropped, none added', self::capabilities($host['CapDrop'] ?? null) === ['ALL'] && $added === [], 'add ' . implode(',', $added));
        $processes = self::processes($container, $docker);
        // The shell that starts clamd, and starts it again after the e2e suite stopped it, and clamd: nothing else.
        $clamd = array_filter($processes, static fn (array $p): bool => str_starts_with($p['args'], 'clamd '));
        $shell = array_filter($processes, static fn (array $p): bool => str_starts_with($p['args'], '/bin/sh -c '));
        $results[] = self::result('clamav-e2e: its shell and clamd are the only processes, as uid ' . self::UID,
            count($processes) === 2 && count($clamd) === 1 && count($shell) === 1 && array_unique(array_column($processes, 'uid')) === [self::UID],
            implode('; ', array_map(static fn (array $p): string => $p['uid'] . ' ' . $p['args'], $processes)));

        // Without the official database VERSION is the engine alone.
        return array_merge($results, self::answers('clamav-e2e', $container, '/^ClamAV ' . preg_quote($version, '/') . '(\/.*)?$/', self::TEST_SIGNATURE, $docker));
    }

    /** The ClamAV version docker/clamav/Dockerfile pins, or null when it does not pin one by tag and digest. */
    public static function pinnedVersion(string $dockerfile): ?string
    {
        return preg_match('/^FROM clamav\/clamav:(\d+\.\d+\.\d+)@sha256:[0-9a-f]{64}$/m', $dockerfile, $m) === 1 ? $m[1] : null;
    }

    /** clamd's INSTREAM command with one chunk. */
    public static function instream(string $bytes): string
    {
        return "zINSTREAM\0" . pack('N', strlen($bytes)) . $bytes . pack('N', 0);
    }

    /** The EICAR test string, only ever in memory. */
    public static function eicar(): string
    {
        return strrev(self::RACIE);
    }

    /**
     * What clamd answers: PING, VERSION, a clean stream and the EICAR string.
     *
     * @param callable(list<string>, string): array{0: int, 1: string} $docker
     * @return list<array{name: string, ok: bool, detail: string}>
     */
    private static function answers(string $service, string $container, string $version, string $signature, callable $docker): array
    {
        $ask = static function (string $bytes) use ($container, $docker): string {
            [, $out] = $docker(['docker', 'exec', '--interactive', $container, 'nc', 'localhost', '3310'], $bytes);
            return trim($out, "\0\r\n ");
        };
        $pong = $ask("zPING\0");
        $says = $ask("zVERSION\0");
        $clean = $ask(self::instream("Subject: hello\r\n\r\nA clean message.\r\n"));
        $found = $ask(self::instream(self::eicar()));
        return [
            self::result("$service: clamd answers PING", $pong === 'PONG', self::clip($pong)),
            self::result("$service: clamd answers VERSION with the pinned release", preg_match($version, $says) === 1, self::clip($says)),
            self::result("$service: a clean stream is clean", $clean === 'stream: OK', self::clip($clean)),
            self::result("$service: the EICAR test string is found", $found === "stream: $signature FOUND", self::clip($found)),
        ];
    }

    /**
     * @param array<string, mixed> $inspect
     * @return list<array{name: string, ok: bool, detail: string}>
     */
    private static function common(string $service, array $inspect): array
    {
        $host = is_array($inspect['HostConfig'] ?? null) ? $inspect['HostConfig'] : [];
        $state = is_array($inspect['State'] ?? null) ? $inspect['State'] : [];
        $network = is_array($inspect['NetworkSettings'] ?? null) ? $inspect['NetworkSettings'] : [];
        $health = is_array($state['Health'] ?? null) ? (string) ($state['Health']['Status'] ?? '') : 'no health check';
        $security = is_array($host['SecurityOpt'] ?? null) ? array_map('strval', $host['SecurityOpt']) : [];
        $published = MailserverImageCheck::publishedPorts($host, $network);
        return [
            self::result("$service: Docker's health check says healthy", ($state['Running'] ?? false) === true && $health === 'healthy', $health),
            self::result("$service: the root filesystem is read-only", ($host['ReadonlyRootfs'] ?? false) === true, var_export($host['ReadonlyRootfs'] ?? null, true)),
            self::result("$service: it cannot gain privileges", in_array('no-new-privileges:true', $security, true), implode(',', $security)),
            self::result("$service: no port is published on the host", $published === [], $published === [] ? 'none' : implode(', ', $published)),
        ];
    }

    /**
     * @param callable(list<string>, string): array{0: int, 1: string} $docker
     * @return array<string, mixed>|null
     */
    private static function inspect(string $container, callable $docker): ?array
    {
        [$code, $json] = $docker(['docker', 'inspect', '--format', '{{json .}}', $container], '');
        $inspect = $code === 0 ? json_decode(trim($json), true, 64) : null;
        return is_array($inspect) ? $inspect : null;
    }

    /**
     * @param callable(list<string>, string): array{0: int, 1: string} $docker
     * @return list<array{uid: string, args: string}>
     */
    private static function processes(string $container, callable $docker): array
    {
        [$code, $top] = $docker(['docker', 'top', $container, '-o', 'pid,uid,args'], '');
        $processes = [];
        foreach ($code === 0 ? (preg_split('/\R/', $top) ?: []) : [] as $line) {
            if (preg_match('/^\s*\d+\s+(\d+)\s+(\S.*?)\s*$/', $line, $m) === 1) {
                $processes[] = ['uid' => $m[1], 'args' => $m[2]];
            }
        }
        return $processes;
    }

    /** @return list<string> sorted, without the CAP_ some Docker versions put in front */
    private static function capabilities(mixed $list): array
    {
        $names = array_map(static fn (mixed $c): string => (string) preg_replace('/^CAP_/', '', strtoupper((string) $c)), is_array($list) ? array_values($list) : []);
        sort($names);
        return $names;
    }

    /** @return array{name: string, ok: bool, detail: string} */
    private static function result(string $name, bool $ok, string $detail): array
    {
        return ['name' => $name, 'ok' => $ok, 'detail' => $detail];
    }

    private static function clip(string $s): string
    {
        $s = trim((string) preg_replace('/[^\x21-\x7e]+/', ' ', $s));
        return $s === '' ? 'no answer' : (strlen($s) > 200 ? substr($s, 0, 200) . '…' : $s);
    }
}
