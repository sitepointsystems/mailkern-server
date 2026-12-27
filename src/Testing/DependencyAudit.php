<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Testing;

/**
 * The dependency audit of bin/dependency-audit (PKG-2): `composer audit --locked` and `npm audit` over the lock files.
 * It fails on a fault rated high or critical that has a fix, unless dependency-audit-exceptions.txt names the
 * advisory and its end date has not passed. Every other fault is shown and does not fail. An answer that cannot be
 * read, an unreachable advisory service included, is never a clean one.
 *
 * Loaded by path, without vendor/, and run by the PHP of a GitHub runner too: no syntax newer than PHP 8.3.
 */
final class DependencyAudit
{
    public const EXCEPTIONS = 'dependency-audit-exceptions.txt';
    public const PASSED = 0;
    public const FAILED = 1;
    public const UNAUDITED = 2;

    private const BLOCKING = ['high', 'critical'];

    /**
     * @param \Closure(): array{string, int} $composer runs `composer audit --locked --format=json`: stdout and exit code
     * @param \Closure(): array{string, int} $npm      runs `npm audit --json`: stdout and exit code
     * @param \Closure(string): list<string> $released every released version of a Composer package; throws when unknown
     * @param string                         $today    Y-m-d
     * @return array{int, list<string>} the exit code and the lines to print
     */
    public static function run(string $root, \Closure $composer, \Closure $npm, \Closure $released, string $today): array
    {
        [$exceptions, $invalid] = self::exceptions(is_file("$root/" . self::EXCEPTIONS) ? (string) file_get_contents("$root/" . self::EXCEPTIONS) : '');
        $lines = array_map(static fn (string $line): string => 'FAIL ' . self::EXCEPTIONS . ": $line", $invalid);
        $failed = count($invalid);
        $unaudited = 0;
        $findings = [];
        foreach ([
            'composer' => static fn (): array => self::composerFindings($composer(), (string) @file_get_contents("$root/composer.lock"), $released),
            'npm' => static fn (): array => self::npmFindings($npm()),
        ] as $tool => $audit) {
            try {
                array_push($findings, ...$audit());
            } catch (\RuntimeException $e) {
                $lines[] = "NOT AUDITED $tool: " . $e->getMessage();
                $unaudited++;
            }
        }
        foreach ($findings as $finding) {
            $what = sprintf('%s %s: %s, %s, %s', $finding['tool'], $finding['package'], $finding['ids'][0] ?? 'no number', $finding['severity'], $finding['title']);
            if (!in_array($finding['severity'], self::BLOCKING, true)) {
                $lines[] = "shown $what (rated below high, or not rated)";
                continue;
            }
            if (!$finding['fix']) {
                $lines[] = "shown $what (no fix yet)";
                continue;
            }
            $excepted = null;
            foreach ($exceptions as $exception) {
                // The latest end date wins when two lines name the same fault.
                if (in_array($exception['id'], $finding['ids'], true) && ($excepted === null || $exception['until'] > $excepted['until'])) {
                    $excepted = $exception;
                }
            }
            if ($excepted !== null && $today <= $excepted['until']) {
                $lines[] = "excepted $what (until {$excepted['until']}: {$excepted['reason']})";
                continue;
            }
            $lines[] = "FAIL $what (has a fix" . ($excepted === null ? ')' : "; its exception ended {$excepted['until']})");
            $failed++;
        }
        // A found fault says "failed" also when the other tool could not be asked.
        [$code, $status] = $failed > 0 ? [self::FAILED, 'failed'] : ($unaudited > 0 ? [self::UNAUDITED, 'unaudited'] : [self::PASSED, 'passed']);
        $lines[] = "MAILKERN-AUDIT: status=$status findings=" . count($findings) . " failing=$failed unaudited=$unaudited";
        return [$code, $lines];
    }

    /**
     * One exception per line: the advisory's number, the last day it holds (YYYY-MM-DD), the reason. # starts a comment line.
     *
     * @return array{list<array{id: string, until: string, reason: string}>, list<string>} the exceptions and what is wrong
     */
    public static function exceptions(string $text): array
    {
        $exceptions = $invalid = [];
        foreach (preg_split('/\R/', $text) ?: [] as $number => $line) {
            $line = trim($line);
            if ($line === '' || $line[0] === '#') {
                continue;
            }
            if (preg_match('/^(\S+)\s+(\d{4})-(\d{2})-(\d{2})\s+(\S.*)$/', $line, $m) !== 1 || !checkdate((int) $m[3], (int) $m[4], (int) $m[2])) {
                $invalid[] = 'line ' . ($number + 1) . ' is not "<advisory number> <YYYY-MM-DD> <reason>"';
                continue;
            }
            $exceptions[] = ['id' => $m[1], 'until' => "$m[2]-$m[3]-$m[4]", 'reason' => $m[5]];
        }
        return [$exceptions, $invalid];
    }

    /**
     * @param array{string, int} $answer
     * @return list<array{tool: string, package: string, ids: list<string>, severity: string, title: string, fix: bool}>
     */
    private static function composerFindings(array $answer, string $lock, \Closure $released): array
    {
        [$output, $exit] = $answer;
        $report = self::json($output);
        if (!is_array($report['advisories'] ?? null)) {
            throw new \RuntimeException("composer audit gave no report (exit $exit)");
        }
        if (($report['unreachable-repositories'] ?? []) !== []) {
            throw new \RuntimeException('composer audit could not reach every advisory source');
        }
        $installed = [];
        $locked = self::json($lock);
        foreach (array_merge($locked['packages'] ?? [], $locked['packages-dev'] ?? []) as $package) {
            $installed[$package['name']] = $package['version'];
        }
        $findings = [];
        // ignored-advisories: an ignore in composer.json has no end date, so it does not count here.
        foreach ([$report['advisories'], $report['ignored-advisories'] ?? []] as $packages) {
            foreach ($packages as $package => $advisories) {
                foreach ($advisories as $advisory) {
                    $severity = strtolower((string) ($advisory['severity'] ?? '')) ?: 'unrated';
                    $ids = [$advisory['advisoryId'] ?? null, $advisory['cve'] ?? null, ...array_column($advisory['sources'] ?? [], 'remoteId')];
                    $findings[] = [
                        'tool' => 'composer',
                        'package' => (string) $package,
                        'ids' => array_values(array_filter($ids, 'is_string')),
                        'severity' => $severity,
                        'title' => (string) ($advisory['title'] ?? ''),
                        // Asked only where the answer decides something.
                        'fix' => in_array($severity, self::BLOCKING, true)
                            && self::hasFix($installed[$package] ?? '', (string) ($advisory['affectedVersions'] ?? ''), $released((string) $package)),
                    ];
                }
            }
        }
        // Composer exits with a bit for faults and one for abandoned packages: a failure without either is something else.
        if ($findings === [] && $exit !== 0 && ($report['abandoned'] ?? []) === []) {
            throw new \RuntimeException("composer audit failed (exit $exit)");
        }
        return $findings;
    }

    /**
     * Whether a stable version newer than the installed one is outside the affected ranges. What cannot be compared
     * counts as fixable, so that it fails and a person looks.
     *
     * @param list<string> $released
     */
    public static function hasFix(string $installed, string $affected, array $released): bool
    {
        $installed = self::version($installed);
        $ranges = [];
        foreach (preg_split('/\s*\|\|?\s*/', trim($affected)) ?: [] as $range) {
            $constraints = [];
            foreach (explode(',', $range) as $constraint) {
                if (preg_match('/^\s*(>=|<=|==|!=|>|<|=)?\s*(v?\d[\w.-]*)\s*$/', $constraint, $m) !== 1 || self::version($m[2]) === null) {
                    return true;
                }
                $constraints[] = [$m[1] === '' ? '=' : $m[1], self::version($m[2])];
            }
            $ranges[] = $constraints;
        }
        if ($installed === null) {
            return true;
        }
        foreach ($released as $candidate) {
            $version = self::version($candidate);
            if ($version === null || str_contains($version, '-') || version_compare($version, $installed, '<=')) {
                continue;
            }
            foreach ($ranges as $constraints) {
                foreach ($constraints as [$operator, $bound]) {
                    if (!version_compare($version, $bound, $operator)) {
                        continue 2;
                    }
                }
                continue 2; // inside this range: affected
            }
            return true;
        }
        return false;
    }

    /** A version with four numbers, so that 1.0 and 1.0.0 are equal; null for a branch name. */
    private static function version(string $version): ?string
    {
        if (preg_match('/^v?(\d+(?:\.\d+){0,3})(-[A-Za-z0-9.]+)?$/', trim($version), $m) !== 1) {
            return null;
        }
        return implode('.', array_pad(explode('.', $m[1]), 4, '0')) . ($m[2] ?? '');
    }

    /**
     * @param array{string, int} $answer
     * @return list<array{tool: string, package: string, ids: list<string>, severity: string, title: string, fix: bool}>
     */
    private static function npmFindings(array $answer): array
    {
        [$output, $exit] = $answer;
        $report = self::json($output);
        if (!is_array($report['vulnerabilities'] ?? null) || !is_array($report['metadata'] ?? null)) {
            throw new \RuntimeException("npm audit gave no report (exit $exit)");
        }
        $findings = [];
        foreach ($report['vulnerabilities'] as $name => $vulnerability) {
            foreach ($vulnerability['via'] ?? [] as $advisory) {
                // A string names the package the fault comes through; its own entry holds the advisory.
                if (!is_array($advisory)) {
                    continue;
                }
                $ids = [basename((string) ($advisory['url'] ?? '')), (string) ($advisory['source'] ?? '')];
                $findings[] = [
                    'tool' => 'npm',
                    'package' => (string) $name,
                    'ids' => array_values(array_filter($ids, static fn (string $id): bool => $id !== '')),
                    'severity' => strtolower((string) ($advisory['severity'] ?? '')) ?: 'unrated',
                    'title' => (string) ($advisory['title'] ?? ''),
                    'fix' => ($vulnerability['fixAvailable'] ?? true) !== false,
                ];
            }
        }
        return $findings;
    }

    /** @return array<mixed> empty when the text is no JSON object or array */
    private static function json(string $text): array
    {
        $decoded = json_decode($text, true);
        return is_array($decoded) ? $decoded : [];
    }
}
