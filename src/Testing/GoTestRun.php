<?php

declare(strict_types=1);

namespace Mailkern\Testing;

/**
 * The verdict of a Go test run (`php bin/test --go`): reads the event stream of `go test -json` and decides, the
 * way TestRunVerdict decides for PHPUnit, whether the run passed. Loaded by path from bin/test, so it uses
 * nothing but PHP itself.
 *
 * A run passes only when:
 * - every package that started ends with a package result;
 * - at least one package passes and none fails;
 * - no package failed to build;
 * - at least one test ran when test files exist;
 * - `go test` exited with 0.
 *
 * A stream with no package result at all is a run without a summary, and a failure, whatever the exit code.
 * Go counts no assertions, so the verdict line always says `assertions=0`. Tests are counted at the top level
 * (TestX, FuzzX and ExampleX, not their subtests), the way `go test` lists them.
 */
final class GoTestRun
{
    /** The compose service the tests run in (compose.local.yml, profile mailserver; M0 slice 3). */
    public const string SERVICE = 'tests-go';

    /** The race detector's service (#1143): the race stage of mailserver/Dockerfile, the toolchain with a C compiler. */
    public const string RACE_SERVICE = 'tests-go-race';

    /** What `php bin/test --go-race` checks when no package is named: the store, health and the daemon, ./server (#1143, #1427). */
    public const array RACE_PACKAGES = ['./internal/store/...', './internal/health', './server'];

    /** The race detector makes the tests several times slower than go test's default limit of 10 minutes allows. */
    public const string RACE_TIMEOUT = '90m';

    /** Lines longer than this are not decoded; no event of ours comes close. */
    private const int MAX_LINE_BYTES = 1048576;

    /** How many names a reason lists before it says "and n more". */
    private const int NAMES_IN_REASON = 5;

    /**
     * The command for a Go test run: `go test -json` in the tests-go service, which builds the toolchain stage
     * of mailserver/Dockerfile (the one place the approved Go image is named) and runs it with no network and
     * the module mounted read-only.
     *
     * @param list<string> $compose the `docker compose -f …` prefix
     * @param list<string> $goTestArgs arguments after `go test -json`; without a package (`./…`), `./...` is added
     * @return list<string>
     */
    public static function command(array $compose, string $project, array $goTestArgs): array
    {
        $hasPackage = array_filter($goTestArgs, static fn (string $a): bool => str_starts_with($a, './')) !== [];
        if (!$hasPackage) {
            $goTestArgs[] = './...';
        }
        return array_merge($compose, ['--project-name', $project, '--progress', 'quiet', 'run', '--rm', self::SERVICE, 'go', 'test', '-json'], $goTestArgs);
    }

    /**
     * The command for a race run (#1143): `go test -json -race` in the tests-go-race service, over RACE_PACKAGES unless
     * a ./ package is named, with a limit of RACE_TIMEOUT unless -timeout is given.
     *
     * @param list<string> $compose
     * @param list<string> $goTestArgs
     * @return list<string>
     */
    public static function raceCommand(array $compose, string $project, array $goTestArgs): array
    {
        $hasPackage = array_filter($goTestArgs, static fn (string $a): bool => str_starts_with($a, './')) !== [];
        $hasTimeout = array_filter($goTestArgs, static fn (string $a): bool => $a === '-timeout' || str_starts_with($a, '-timeout=')) !== [];
        $flags = $hasTimeout ? ['-race'] : ['-race', '-timeout=' . self::RACE_TIMEOUT];
        if (!$hasPackage) {
            $goTestArgs = array_merge($goTestArgs, self::RACE_PACKAGES);
        }
        return array_merge($compose, ['--project-name', $project, '--progress', 'quiet', 'run', '--rm', self::RACE_SERVICE, 'go', 'test', '-json'], $flags, $goTestArgs);
    }

    /** Fuzzing time per target: at least 1 s, at most 10 minutes. */
    public const int MAX_FUZZ_SECONDS = 600;

    /**
     * The command that lists the fuzz targets: `go test -list ^Fuzz ./...` in tests-go.
     *
     * @param list<string> $compose
     * @return list<string>
     */
    public static function listFuzzCommand(array $compose, string $project): array
    {
        return array_merge($compose, ['--project-name', $project, '--progress', 'quiet', 'run', '--rm', self::SERVICE, 'go', 'test', '-list', '^Fuzz', './...']);
    }

    /**
     * The fuzz targets in the output of `go test -list ^Fuzz ./...`: each name is printed before its package's
     * "ok" line. Packages become ./relative paths inside the module.
     *
     * @return list<array{package: string, target: string}>
     */
    public static function fuzzTargets(string $listOutput, string $modulePath): array
    {
        $targets = [];
        $pending = [];
        foreach (preg_split('/\R/', $listOutput) ?: [] as $line) {
            $line = rtrim($line);
            if (preg_match('/^Fuzz[A-Za-z0-9_]*$/', $line) === 1) {
                $pending[] = $line;
                continue;
            }
            if (preg_match('/^ok\s+(\S+)/', $line, $m) === 1) {
                $package = $m[1] === $modulePath ? '.' : (str_starts_with($m[1], $modulePath . '/') ? './' . substr($m[1], strlen($modulePath) + 1) : null);
                if ($package !== null) {
                    foreach ($pending as $target) {
                        $targets[] = ['package' => $package, 'target' => $target];
                    }
                }
                $pending = [];
            }
        }
        return $targets;
    }

    /** The module path from go.mod's `module` line, or null. */
    public static function modulePath(string $goMod): ?string
    {
        return preg_match('/^module\s+(\S+)\s*$/m', $goMod, $m) === 1 ? $m[1] : null;
    }

    /**
     * The command that fuzzes one target for $seconds in tests-go. The module is mounted read-only, so the run
     * works on a copy in the container; when the target fails, Go writes the failing input under
     * testdata/fuzz/<target>/, and the run copies that folder to $outDir on the host (mounted at /out).
     *
     * @param list<string> $compose
     * @return list<string>
     */
    public static function fuzzCommand(array $compose, string $project, string $package, string $target, int $seconds, string $outDir): array
    {
        if (preg_match('#^\.(/[a-z0-9_.-]+)*$#', $package) !== 1 || str_contains($package, '..')) {
            throw new \InvalidArgumentException("Not a package of the module: $package");
        }
        if (preg_match('/^Fuzz[A-Za-z0-9_]*$/', $target) !== 1) {
            throw new \InvalidArgumentException("Not a fuzz target: $target");
        }
        if ($seconds < 1 || $seconds > self::MAX_FUZZ_SECONDS) {
            throw new \InvalidArgumentException('The fuzzing time must be 1 to ' . self::MAX_FUZZ_SECONDS . ' seconds');
        }
        $script = 'cp -r /src /tmp/module && cd /tmp/module'
            . ' && go test -run "^$" -fuzz "^${FUZZ_TARGET}$" -fuzztime "${FUZZ_SECONDS}s" "${FUZZ_PACKAGE}";'
            . ' status=$?;'
            . ' if [ "$status" -ne 0 ] && [ -d "${FUZZ_PACKAGE}/testdata/fuzz/${FUZZ_TARGET}" ]; then'
            . ' mkdir -p "/out/${FUZZ_TARGET}" && cp -r "${FUZZ_PACKAGE}/testdata/fuzz/${FUZZ_TARGET}/." "/out/${FUZZ_TARGET}/"; fi;'
            . ' exit $status';
        return array_merge($compose, [
            '--project-name', $project, '--progress', 'quiet', 'run', '--rm',
            '--volume', $outDir . ':/out',
            '--env', 'FUZZ_PACKAGE=' . $package,
            '--env', 'FUZZ_TARGET=' . $target,
            '--env', 'FUZZ_SECONDS=' . $seconds,
            self::SERVICE, 'sh', '-c', $script,
        ]);
    }

    /** The image of the toolchain stage, read from mailserver/Dockerfile, or null when the line is not there. */
    public static function toolchainImage(string $dockerfile): ?string
    {
        if (preg_match('/^FROM\s+(\S+)\s+AS\s+toolchain\s*$/mi', $dockerfile, $m) !== 1) {
            return null;
        }
        return $m[1];
    }

    /** @param string $stream everything `go test -json` printed, stdout and stderr together */
    public static function verdict(string $stream, int $exitCode, int $testFiles): TestRunVerdict
    {
        $packages = [];      // package => its result: pass, fail or skip
        $started = [];       // package => true
        $buildFailed = [];   // package or import path => true
        $tests = 0;
        $skipped = 0;
        $failedTests = [];
        $running = [];       // "package test" => true while a top-level test has run but not ended
        $panicked = [];      // package => true when its output shows a panic

        foreach (self::events($stream) as $e) {
            $action = $e['Action'];
            if ($action === 'build-fail') {
                $buildFailed[self::shortName($e['ImportPath'] ?? '?')] = true;
                continue;
            }
            $package = $e['Package'] ?? null;
            if (!is_string($package) || $package === '') {
                continue;
            }
            $test = $e['Test'] ?? null;
            if ($test === null) {
                match ($action) {
                    'start' => $started[$package] = true,
                    'pass', 'fail', 'skip' => $packages[$package] = $action,
                    default => null,
                };
                if ($action === 'fail' && isset($e['FailedBuild'])) {
                    $buildFailed[$package] = true;
                }
                if ($action === 'output' && str_starts_with((string) ($e['Output'] ?? ''), 'panic: ')) {
                    $panicked[$package] = true;
                }
                continue;
            }
            if (!is_string($test) || str_contains($test, '/')) {
                if ($action === 'output' && str_starts_with((string) ($e['Output'] ?? ''), 'panic: ')) {
                    $panicked[$package] = true;
                }
                continue; // subtests are not counted
            }
            $key = $package . ' ' . $test;
            switch ($action) {
                case 'run':
                    $running[$key] = true;
                    break;
                case 'pass':
                case 'fail':
                case 'skip':
                    unset($running[$key]);
                    $tests++;
                    if ($action === 'skip') {
                        $skipped++;
                    }
                    if ($action === 'fail') {
                        $failedTests[] = $test;
                    }
                    break;
                case 'output':
                    if (str_starts_with((string) ($e['Output'] ?? ''), 'panic: ')) {
                        $panicked[$package] = true;
                    }
                    break;
            }
        }

        if ($buildFailed !== []) {
            return TestRunVerdict::of('failed', $tests, $skipped, 'build-failed: ' . self::names(array_keys($buildFailed)));
        }
        if ($packages === []) {
            return TestRunVerdict::of('failed', 0, 0, "no-summary: go test printed no package result, which counts as a failure (exit code $exitCode)");
        }
        $unfinished = array_keys(array_diff_key($started, $packages));
        if ($unfinished !== []) {
            return TestRunVerdict::of('failed', $tests, $skipped, 'no-summary: no result for ' . self::names($unfinished) . ", which counts as a failure (exit code $exitCode)");
        }
        if ($running !== []) {
            return TestRunVerdict::of('failed', $tests, $skipped, 'test-binary-died: ' . self::names(array_map(static fn (string $k): string => explode(' ', $k, 2)[1], array_keys($running))) . ' never ended');
        }
        $failedPackages = array_keys(array_filter($packages, static fn (string $r): bool => $r === 'fail'));
        if ($failedPackages !== []) {
            $what = $failedTests !== [] ? count($failedTests) . ' test(s) failed: ' . self::names($failedTests) : 'package(s) failed: ' . self::names($failedPackages);
            $panic = array_intersect_key($panicked, array_flip($failedPackages)) !== [] ? ', with a panic' : '';
            return TestRunVerdict::of('failed', $tests, $skipped, $what . $panic);
        }
        if ($tests === 0) {
            if ($testFiles > 0) {
                return TestRunVerdict::of('failed', 0, 0, "zero-tests: $testFiles test file(s) exist but no test ran");
            }
            return TestRunVerdict::of('none', 0, 0, 'the module has no tests yet');
        }
        if (!in_array('pass', $packages, true)) {
            return TestRunVerdict::of('failed', $tests, $skipped, 'no package passed');
        }
        if ($exitCode !== 0) {
            return TestRunVerdict::of('failed', $tests, $skipped, 'go-test-exit-' . $exitCode);
        }
        return TestRunVerdict::of('passed', $tests, $skipped, 'ok');
    }

    /**
     * What a person reads: each package's result line, the whole output of every failed test, and any line
     * that is not an event (the go command's own errors).
     */
    public static function report(string $stream): string
    {
        $lines = [];
        $testOutput = [];   // "package test" => output so far
        $failed = [];
        foreach (preg_split('/\R/', $stream) ?: [] as $raw) {
            $e = self::decode($raw);
            if ($e === null) {
                if (trim($raw) !== '') {
                    $lines[] = rtrim($raw);
                }
                continue;
            }
            $output = (string) ($e['Output'] ?? '');
            $test = $e['Test'] ?? null;
            if ($e['Action'] === 'build-output') {
                $lines[] = rtrim($output);
            } elseif ($test === null && $e['Action'] === 'output' && preg_match('/^(ok |FAIL|\?   |panic: )/', $output) === 1) {
                $lines[] = rtrim($output);
            } elseif (is_string($test) && $e['Action'] === 'output') {
                $root = explode('/', $test, 2)[0];
                $testOutput[($e['Package'] ?? '') . ' ' . $root] = ($testOutput[($e['Package'] ?? '') . ' ' . $root] ?? '') . $output;
            } elseif (is_string($test) && $e['Action'] === 'fail' && !str_contains($test, '/')) {
                $failed[] = ($e['Package'] ?? '') . ' ' . $test;
            }
        }
        $out = [];
        foreach ($failed as $key) {
            $out[] = '--- ' . $key;
            $out[] = rtrim($testOutput[$key] ?? '(no output)');
        }
        return implode(PHP_EOL, array_merge($out, $lines)) . PHP_EOL;
    }

    /** @return iterable<array<string, mixed>> */
    private static function events(string $stream): iterable
    {
        foreach (preg_split('/\R/', $stream) ?: [] as $raw) {
            $e = self::decode($raw);
            if ($e !== null) {
                yield $e;
            }
        }
    }

    /** @return array<string, mixed>|null an event with a string Action, or null for anything else */
    private static function decode(string $raw): ?array
    {
        $raw = trim($raw);
        if ($raw === '' || $raw[0] !== '{' || strlen($raw) > self::MAX_LINE_BYTES) {
            return null;
        }
        $e = json_decode($raw, true, 4);
        if (!is_array($e) || !is_string($e['Action'] ?? null)) {
            return null;
        }
        return $e;
    }

    /** "example.com/a [example.com/a.test]" → "example.com/a" */
    private static function shortName(mixed $importPath): string
    {
        return is_string($importPath) ? explode(' ', $importPath, 2)[0] : '?';
    }

    /** @param list<string> $names */
    private static function names(array $names): string
    {
        $names = array_values(array_unique($names));
        sort($names);
        $shown = array_slice($names, 0, self::NAMES_IN_REASON);
        $more = count($names) - count($shown);
        return implode(', ', $shown) . ($more > 0 ? " and $more more" : '');
    }
}
