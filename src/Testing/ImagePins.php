<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Testing;

use RuntimeException;

/**
 * The pins of the repository's container images and workflow actions (PKG-1), for `php bin/image-pins` and for the
 * architecture test that fails on a floating tag. Loaded by path from bin/image-pins, so it uses nothing but PHP
 * itself.
 *
 * An image is pinned as `name:tag@sha256:<digest>`: the digest decides what is pulled, the tag says which version it
 * is and is what the pin is compared with. An action is pinned as `owner/repo@<commit> # <tag>`, the same way.
 *
 * Read are every Dockerfile (FROM, and an image named by COPY --from or a mount's from=), every Compose file (image:)
 * and every workflow (uses:, image:, container:). The `# syntax=` line of a Dockerfile is not read.
 */
final class ImagePins
{
    private const string DIGEST = 'sha256:[0-9a-f]{64}';

    /**
     * Every image and action the repository names.
     *
     * @return list<array{file: string, line: int, kind: 'image'|'action', name: string, tag: ?string, pin: ?string}>
     *         name is `image:tag` without the digest, or `owner/repo[/path]`; tag is what the pin is compared with;
     *         pin is the digest or commit, null where there is none
     */
    public static function references(string $root): array
    {
        $found = [];
        foreach (self::files($root) as $file => $type) {
            $lines = preg_split('/\R/', (string) file_get_contents("$root/$file")) ?: [];
            $stages = [];
            foreach ($lines as $i => $line) {
                if (preg_match('/^\s*#/', $line) === 1) {
                    continue;
                }
                $refs = [];
                if ($type === 'dockerfile') {
                    if (preg_match('/^\s*FROM\s+(?:--\S+\s+)*(\S+)(?:\s+AS\s+(\S+))?/i', $line, $m) === 1) {
                        $refs[] = $m[1];
                    }
                    if (preg_match_all('/(?:--from=|[=,]from=)([^\s,]+)/i', $line, $from) > 0) {
                        array_push($refs, ...$from[1]);
                    }
                    // An earlier stage, its number and the empty image are not pulled from a registry.
                    $refs = array_filter($refs, static fn (string $ref): bool => $ref !== 'scratch'
                        && !ctype_digit($ref) && !in_array(strtolower($ref), $stages, true));
                    if (isset($m[2])) {
                        $stages[] = strtolower($m[2]);
                    }
                } else {
                    $keys = $type === 'workflow' ? 'image|container' : 'image';
                    if (preg_match('/(?:^\s*(?:-\s+)?|[{,]\s*)(?:' . $keys . '):\s*["\']?([^\s"\',{}#]+)/', $line, $m) === 1) {
                        $refs[] = $m[1];
                    }
                    if ($type === 'workflow' && preg_match('/(?:^\s*(?:-\s+)?|[{,]\s*)uses:\s*["\']?([^\s"\',{}#]+)["\']?(?:\s*#\s*(\S+))?/', $line, $m) === 1) {
                        if (str_starts_with($m[1], 'docker://')) {
                            $refs[] = substr($m[1], strlen('docker://'));
                        } elseif (!str_starts_with($m[1], './')) {
                            [$name, $version] = array_pad(explode('@', $m[1], 2), 2, '');
                            $pinned = preg_match('/^[0-9a-f]{40}$/', $version) === 1;
                            $found[] = ['file' => $file, 'line' => $i + 1, 'kind' => 'action', 'name' => $name,
                                'tag' => $pinned ? ($m[2] ?? null) : ($version ?: null), 'pin' => $pinned ? $version : null];
                        }
                    }
                }
                foreach ($refs as $ref) {
                    $found[] = ['file' => $file, 'line' => $i + 1, 'kind' => 'image'] + self::image($ref);
                }
            }
        }
        return $found;
    }

    /**
     * What is wrong with the pins, one line each; none when every reference is pinned and the files agree.
     *
     * @return list<string>
     */
    public static function problems(string $root): array
    {
        $problems = [];
        $pins = [];
        foreach (self::references($root) as $ref) {
            $where = "{$ref['file']}:{$ref['line']}: {$ref['name']}";
            if ($ref['pin'] === null) {
                $problems[] = "$where is not pinned";
                continue;
            }
            if ($ref['tag'] === null) {
                $problems[] = "$where is pinned without naming its tag";
                continue;
            }
            // Two files that name one image and tag use one digest: the tests run on what production runs.
            $key = $ref['kind'] === 'action' ? "{$ref['name']} {$ref['tag']}" : $ref['name'];
            $pins[$key] ??= [$ref['pin'], $where];
            if ($pins[$key][0] !== $ref['pin']) {
                $problems[] = "$where has another pin than {$pins[$key][1]}";
            }
        }
        return $problems;
    }

    /**
     * Compares every pin with where its tag points today, and moves the ones behind when asked.
     *
     * @param callable('image'|'action', string, string): string $current the digest or commit of (kind, name, tag)
     *        now; throws RuntimeException when it cannot say
     * @param list<string> $only names to look at, as references() gives them; empty for all
     * @return array{int, list<string>} the exit code (0 nothing left behind, 1 behind or unpinned, 2 not all could be
     *         looked up) and the lines to print
     */
    public static function run(string $root, callable $current, bool $write = false, array $only = []): array
    {
        $references = self::references($root);
        $unknown = array_diff($only, array_column($references, 'name'));
        if ($unknown !== []) {
            return [2, array_map(static fn (string $name): string => "UNKNOWN $name: no file names it", array_values($unknown))];
        }
        $lines = [];
        $looked = [];
        $behind = $unpinned = $failed = $moved = 0;
        foreach ($references as $ref) {
            if ($only !== [] && !in_array($ref['name'], $only, true)) {
                continue;
            }
            $where = "{$ref['file']}:{$ref['line']}";
            if ($ref['pin'] === null || $ref['tag'] === null) {
                $unpinned++;
                $lines[] = "UNPINNED {$ref['name']} ($where)";
                continue;
            }
            $key = "{$ref['kind']} {$ref['name']} {$ref['tag']}";
            if (!array_key_exists($key, $looked)) {
                try {
                    $now = $current($ref['kind'], $ref['name'], $ref['tag']);
                    $form = $ref['kind'] === 'image' ? self::DIGEST : '[0-9a-f]{40}';
                    if (preg_match("/^$form$/", $now) !== 1) {
                        throw new RuntimeException('the answer is not a pin');
                    }
                    $looked[$key] = [$now, null];
                } catch (RuntimeException $e) {
                    $looked[$key] = [null, $e->getMessage()];
                }
            }
            [$now, $error] = $looked[$key];
            if ($now === null) {
                $failed++;
                $lines[] = "UNKNOWN {$ref['name']} ($where): $error";
            } elseif ($now === $ref['pin']) {
                $lines[] = "current {$ref['name']} ($where)";
            } elseif ($write) {
                self::move("$root/{$ref['file']}", $ref['line'], $ref['pin'], $now);
                $moved++;
                $lines[] = "MOVED {$ref['name']} ($where): {$ref['pin']} -> $now";
            } else {
                $behind++;
                $lines[] = "BEHIND {$ref['name']} ($where): {$ref['pin']}, the tag is at $now";
            }
        }
        $lines[] = "MAILKERN-PINS: behind=$behind moved=$moved unpinned=$unpinned unknown=$failed";
        return [$failed > 0 ? 2 : ($behind + $unpinned > 0 ? 1 : 0), $lines];
    }

    /** Replaces the pin on one line and leaves every other byte of the file as it was. */
    private static function move(string $path, int $line, string $old, string $new): void
    {
        $parts = preg_split('/(\R)/', (string) file_get_contents($path), -1, PREG_SPLIT_DELIM_CAPTURE) ?: [];
        $index = ($line - 1) * 2;
        $parts[$index] = str_replace($old, $new, $parts[$index]);
        file_put_contents($path, implode('', $parts));
    }

    /** @return array{name: string, tag: ?string, pin: ?string} */
    private static function image(string $ref): array
    {
        $pin = null;
        if (preg_match('/^(.+)@(' . self::DIGEST . ')$/', $ref, $m) === 1) {
            [, $ref, $pin] = $m;
        }
        // The tag follows the last colon after the last slash: a registry may have a port.
        $tag = preg_match('~:([A-Za-z0-9_][A-Za-z0-9_.-]*)$~', $ref, $m) === 1 ? $m[1] : null;
        return ['name' => $ref, 'tag' => $tag, 'pin' => $pin];
    }

    /** @return array<string, 'dockerfile'|'compose'|'workflow'> the files to read, by path from the root */
    private static function files(string $root): array
    {
        $files = [];
        $walk = static function (string $dir) use (&$walk, &$files, $root): void {
            foreach (scandir($dir === '' ? $root : "$root/$dir") ?: [] as $entry) {
                $path = $dir === '' ? $entry : "$dir/$entry";
                if (in_array($entry, ['.', '..', '.git', 'vendor', 'node_modules'], true)) {
                    continue;
                }
                if (is_dir("$root/$path")) {
                    $walk($path);
                } elseif (preg_match('/^Dockerfile(\..+)?$|\.Dockerfile$/', $entry) === 1) {
                    $files[$path] = 'dockerfile';
                } elseif (preg_match('/^(docker-)?compose(\..+)?\.ya?ml$/', $entry) === 1) {
                    $files[$path] = 'compose';
                } elseif (preg_match('~^\.github/(workflows|actions)/.+\.ya?ml$~', $path) === 1) {
                    $files[$path] = 'workflow';
                }
            }
        };
        $walk('');
        ksort($files);
        return $files;
    }
}
