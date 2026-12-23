<?php

declare(strict_types=1);

namespace Mailkern\Testing;

/**
 * The compose project of one bin/test run, and which leftovers of crashed runs may be removed.
 *
 * Every run gets a name of its own, mailkern-test-<8 random hex characters>, and tears down only that
 * project when it ends. So runs that overlap (an agent's, the merge gate's, a person's) never remove
 * each other's MariaDB, Redis or network.
 *
 * A run that crashed leaves its project behind. At its start, bin/test removes such leftovers, with these
 * limits:
 *  - only projects whose name starts with mailkern-test-;
 *  - only when every container of the project was created more than 30 minutes ago;
 *  - never while the project's "tests" container is still running, so a running run's project is never
 *    removed.
 * A volume or network whose project has no containers left goes by its own age, also after 30 minutes, a
 * network only when no container at all uses it, running or stopped.
 *
 * The browser proofs (bin/proof) follow the same rules under mailkern-proof-, with one difference: their
 * "tests" container is a web server that never ends by itself, so a crashed proof's server would run for
 * ever. A proof's leftovers therefore go by age alone, and bin/proof stops its own run after
 * PROOF_LIMIT_SECONDS, well inside the 30 minutes, so a live proof is never taken for a leftover.
 *
 * Pure functions, no Docker calls: bin/test and bin/proof feed them what `docker ps`, `docker volume` and
 * `docker network` print.
 */
final class TestProject
{
    public const string PREFIX = 'mailkern-test-';
    /** The browser proofs (bin/proof): the same rules under a prefix of their own. */
    public const string PROOF_PREFIX = 'mailkern-proof-';
    public const int STALE_AFTER_SECONDS = 1800;
    /** The longest a browser proof may run before bin/proof stops it. */
    public const int PROOF_LIMIT_SECONDS = 1200;

    /** @param (callable(int): string)|null $randomBytes for tests; random_bytes otherwise */
    public static function newName(?callable $randomBytes = null, string $prefix = self::PREFIX): string
    {
        $bytes = ($randomBytes ?? random_bytes(...))(4);
        return $prefix . bin2hex($bytes);
    }

    /**
     * Projects whose containers are all leftovers of crashed runs.
     *
     * @param list<array{project: string, service: string, state: string, created: int}> $containers
     * @return list<string>
     */
    public static function staleProjects(array $containers, int $now, string $prefix = self::PREFIX): array
    {
        $byProject = [];
        foreach ($containers as $c) {
            if (str_starts_with($c['project'], $prefix)) {
                $byProject[$c['project']][] = $c;
            }
        }
        $stale = [];
        foreach ($byProject as $project => $list) {
            $old = true;
            foreach ($list as $c) {
                $runningRun = $prefix !== self::PROOF_PREFIX && in_array($c['service'], ['tests', 'mailserver-e2e'], true) && $c['state'] === 'running';
                if ($now - $c['created'] <= self::STALE_AFTER_SECONDS || $runningRun) {
                    $old = false;
                    break;
                }
            }
            if ($old) {
                $stale[] = (string) $project;
            }
        }
        sort($stale);
        return $stale;
    }

    /**
     * Volumes left by runs whose containers are already gone: the project's prefix, no container of the
     * project left, and created more than 30 minutes ago (a run creates its volumes just before its
     * containers).
     *
     * @param list<array{name: string, project: string, created: int}> $volumes
     * @param list<string> $projectsWithContainers
     * @return list<string>
     */
    public static function staleVolumes(array $volumes, array $projectsWithContainers, int $now, string $prefix = self::PREFIX): array
    {
        $stale = [];
        foreach ($volumes as $v) {
            if (str_starts_with($v['project'], $prefix)
                && !in_array($v['project'], $projectsWithContainers, true)
                && $now - $v['created'] > self::STALE_AFTER_SECONDS) {
                $stale[] = $v['name'];
            }
        }
        sort($stale);
        return $stale;
    }

    /**
     * Networks left by runs whose containers are already gone: the project's prefix, no container of the
     * project left, none attached from elsewhere, and created more than 30 minutes ago (a run creates its
     * network just before its containers). Stopped containers count as well: `docker network rm` refuses
     * only a network with a running one.
     *
     * @param list<array{id: string, name: string, project: string, created: int, attached: int}> $networks
     *        attached: how many containers use the network, running or stopped, whatever their project
     * @param list<string> $projectsWithContainers
     * @return array<string, string> name by id, sorted by name
     */
    public static function staleNetworks(array $networks, array $projectsWithContainers, int $now, string $prefix = self::PREFIX): array
    {
        $stale = [];
        foreach ($networks as $n) {
            if (str_starts_with($n['project'], $prefix)
                && $n['attached'] === 0
                && !in_array($n['project'], $projectsWithContainers, true)
                && $now - $n['created'] > self::STALE_AFTER_SECONDS) {
                $stale[$n['id']] = $n['name'];
            }
        }
        asort($stale);
        return $stale;
    }

    /**
     * Whether a run failed only because Docker had no address range left for the run's network. Each
     * project needs a network of its own, and Docker's default pools hold about 31 networks on a machine;
     * a run that meets a full pool waits for another run to end and tries again, rather than failing.
     */
    public static function noNetworkLeft(string $output): bool
    {
        return str_contains($output, 'all predefined address pools have been fully subnetted')
            && !str_contains($output, TestRunVerdict::PREFIX);
    }

    /**
     * The compose service a bin/test run goes to:
     *  - `--testsuite mailserver-e2e` (M4.7): mailserver-e2e, which brings mk-mail (mk-mail-e2e) along, with
     *    --use-aliases so mk-mail-e2e reaches the run's container by the service's name. Since M2.8 it holds the SMTP
     *    intake tests too, which Haraka's e2e suite held before;
     *  - anything else: tests.
     *
     * @param list<string> $args bin/test's arguments
     * @return list<string>
     */
    public static function service(array $args): array
    {
        return self::wantsSuite($args, 'mailserver-e2e') ? ['--use-aliases', 'mailserver-e2e'] : ['tests'];
    }

    /** @param list<string> $args */
    private static function wantsSuite(array $args, string $suite): bool
    {
        foreach ($args as $i => $arg) {
            if ($arg === "--testsuite=$suite" || ($arg === '--testsuite' && ($args[$i + 1] ?? null) === $suite)) {
                return true;
            }
        }
        return false;
    }

    /**
     * Docker's time stamps, "2026-12-03 15:55:13 +0100 CET" from `docker ps` or
     * "2026-12-03T14:55:13Z" from `docker volume inspect`, as a Unix time; null when unreadable.
     */
    public static function parseDockerTime(string $value): ?int
    {
        $value = trim($value);
        // `docker ps` adds the zone's name after the offset; the offset alone is exact.
        $value = (string) preg_replace('/^(\S+ \S+ [+-]\d{4}) \S+$/', '$1', $value);
        if ($value === '') {
            return null;
        }
        $time = strtotime($value);
        return $time === false ? null : $time;
    }
}
