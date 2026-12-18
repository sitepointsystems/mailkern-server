<?php

declare(strict_types=1);

namespace Mailkern\Testing;

/**
 * What `php bin/test --go-image` checks on a running mk-mail container (M0 slice 3): the container the
 * mailserver profile of compose.local.yml starts from mailserver/Dockerfile. Loaded by path from bin/test, so
 * it uses nothing but PHP itself. Docker is reached through the $docker callable, which runs a command and
 * returns its exit code and output, so the checks can be tested without Docker.
 */
final class MailserverImageCheck
{
    public const string USER = '10001:10001';

    /**
     * @param callable(list<string>): array{0: int, 1: string} $docker
     * @return list<array{name: string, ok: bool, detail: string}>
     */
    public static function checks(string $container, callable $docker): array
    {
        $results = [];
        [$code, $json] = $docker(['docker', 'inspect', '--format', '{{json .}}', $container]);
        $inspect = $code === 0 ? json_decode(trim($json), true, 64) : null;
        if (!is_array($inspect)) {
            return [self::result('the container can be inspected', false, 'docker inspect failed: ' . self::clip($json))];
        }
        foreach (self::fromInspect($inspect) as $r) {
            $results[] = $r;
        }

        // The process itself, not only the configuration: the user of PID 1 as the kernel sees it.
        // Docker needs the PID column in a custom `docker top` format.
        [$code, $top] = $docker(['docker', 'top', $container, '-o', 'pid,uid,args']);
        $uids = self::uidsFromTop($top);
        $results[] = self::result('every process runs as uid 10001', $code === 0 && $uids !== [] && array_unique($uids) === ['10001'],
            $code === 0 ? 'uids: ' . implode(', ', $uids) : 'docker top failed: ' . self::clip($top));

        // The health check is the binary itself, run the way Docker runs it.
        [$code, $out] = $docker(['docker', 'exec', $container, '/mk-mail', 'healthcheck']);
        $results[] = self::result('mk-mail healthcheck answers ok inside the container', $code === 0 && trim($out) === 'ok', self::clip($out));

        // scratch has no shell: neither of the usual ones can be started.
        foreach (['/bin/sh', 'sh'] as $shell) {
            [$code, $out] = $docker(['docker', 'exec', $container, $shell, '-c', 'true']);
            $results[] = self::result("no shell: `$shell` cannot be started", $code !== 0, "exit $code: " . self::clip($out));
        }

        // The admin tool is in the image and runs without a shell too.
        [$code, $out] = $docker(['docker', 'exec', $container, '/mk-admin', 'version']);
        $results[] = self::result('mk-admin runs in the container', $code === 0 && str_starts_with(trim($out), 'mk-admin '), self::clip($out));

        return $results;
    }

    /**
     * The checks that need only `docker inspect`.
     *
     * @param array<string, mixed> $inspect
     * @return list<array{name: string, ok: bool, detail: string}>
     */
    public static function fromInspect(array $inspect): array
    {
        $config = is_array($inspect['Config'] ?? null) ? $inspect['Config'] : [];
        $host = is_array($inspect['HostConfig'] ?? null) ? $inspect['HostConfig'] : [];
        $state = is_array($inspect['State'] ?? null) ? $inspect['State'] : [];
        $network = is_array($inspect['NetworkSettings'] ?? null) ? $inspect['NetworkSettings'] : [];

        $health = is_array($state['Health'] ?? null) ? (string) ($state['Health']['Status'] ?? '') : 'no health check';
        $user = (string) ($config['User'] ?? '');
        $capDrop = is_array($host['CapDrop'] ?? null) ? $host['CapDrop'] : [];
        $capAdd = is_array($host['CapAdd'] ?? null) ? $host['CapAdd'] : [];
        $securityOpt = is_array($host['SecurityOpt'] ?? null) ? $host['SecurityOpt'] : [];
        $published = self::publishedPorts($host, $network);
        $healthTest = is_array($config['Healthcheck']['Test'] ?? null) ? $config['Healthcheck']['Test'] : [];

        return [
            self::result('mk-mail is running', ($state['Running'] ?? false) === true, (string) ($state['Status'] ?? '?')),
            self::result("Docker's health check says healthy", $health === 'healthy', $health),
            self::result('the health check is the binary, not a shell', $healthTest === ['CMD', '/mk-mail', 'healthcheck'], implode(' ', array_map('strval', $healthTest))),
            self::result('it runs as ' . self::USER, $user === self::USER, $user === '' ? 'root (no user set)' : $user),
            self::result('the root filesystem is read-only', ($host['ReadonlyRootfs'] ?? false) === true, var_export($host['ReadonlyRootfs'] ?? null, true)),
            self::result('every capability is dropped, none added', in_array('ALL', $capDrop, true) && $capAdd === [], 'drop ' . implode(',', array_map('strval', $capDrop)) . '; add ' . implode(',', array_map('strval', $capAdd))),
            self::result('it cannot gain privileges', in_array('no-new-privileges:true', $securityOpt, true), implode(',', array_map('strval', $securityOpt))),
            self::result('no port is published on the host', $published === [], $published === [] ? 'none' : implode(', ', $published)),
        ];
    }

    /**
     * The UID column of `docker top <container> -o pid,uid,args`, found by its header. No UID header, no uids.
     *
     * @return list<string>
     */
    public static function uidsFromTop(string $top): array
    {
        $lines = preg_split('/\R/', trim($top)) ?: [];
        $header = preg_split('/\s+/', trim((string) array_shift($lines))) ?: [];
        $column = array_search('UID', array_map('strtoupper', $header), true);
        if ($column === false) {
            return [];
        }
        $uids = [];
        foreach ($lines as $line) {
            $value = preg_split('/\s+/', trim($line))[$column] ?? '';
            if ($value !== '') {
                $uids[] = $value;
            }
        }
        return $uids;
    }

    /**
     * @param array<string, mixed> $host
     * @param array<string, mixed> $network
     * @return list<string>
     */
    public static function publishedPorts(array $host, array $network): array
    {
        $published = [];
        foreach ([$host['PortBindings'] ?? null, $network['Ports'] ?? null] as $map) {
            if (!is_array($map)) {
                continue;
            }
            foreach ($map as $port => $bindings) {
                foreach (is_array($bindings) ? $bindings : [] as $b) {
                    if (is_array($b) && (string) ($b['HostPort'] ?? '') !== '') {
                        $published[] = $port . ' -> ' . ($b['HostIp'] ?? '') . ':' . $b['HostPort'];
                    }
                }
            }
        }
        return array_values(array_unique($published));
    }

    /** @return array{name: string, ok: bool, detail: string} */
    private static function result(string $name, bool $ok, string $detail): array
    {
        return ['name' => $name, 'ok' => $ok, 'detail' => $detail];
    }

    private static function clip(string $s): string
    {
        $s = trim((string) preg_replace('/\s+/', ' ', $s));
        return strlen($s) > 200 ? substr($s, 0, 200) . '…' : $s;
    }
}
