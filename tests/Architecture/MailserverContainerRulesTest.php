<?php

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use PHPUnit\Framework\TestCase;
use Symfony\Component\Yaml\Yaml;

/**
 * Rules over the mail server's Dockerfile and its compose services (M0 slice 3, docs/MAILSERVER.md section 0): one
 * approved Go image, named in one place; a scratch runtime as uid 10001 that checks its own health; the
 * mailserver profile in compose.local.yml only, with no published port; nothing in the production compose file.
 * `php bin/test --go-image` checks the same things on the running container.
 */
final class MailserverContainerRulesTest extends TestCase
{
    private const string DOCKERFILE = 'mailserver/Dockerfile';

    public function testTheGoImageIsTheApprovedOnePinnedByDigest(): void
    {
        self::assertMatchesRegularExpression(
            '/^golang:1\.27\.5-alpine3\.24@sha256:[0-9a-f]{64}$/',
            $this->toolchainImage(),
            'The toolchain stage must be the Go image the owner approved (question 350; Go 1.27.5 in question 1039), by tag and digest. Another image is a dependency: ask first.',
        );
    }

    public function testTheDigestIsWrittenInExactlyOnePlace(): void
    {
        $digest = substr($this->toolchainImage(), strpos($this->toolchainImage(), '@sha256:') + 8);
        $found = [];
        foreach (['Dockerfile', 'docker-compose.yml', 'compose.local.yml', '.github', 'bin', 'src', 'tests', 'mailserver', 'docker'] as $path) {
            foreach ($this->files($this->root() . '/' . $path) as $file) {
                if (str_contains((string) file_get_contents($file), $digest)) {
                    $found[] = substr($file, strlen($this->root()) + 1);
                }
            }
        }
        self::assertSame([self::DOCKERFILE], str_replace('\\', '/', $found), 'The Go image digest must live only in ' . self::DOCKERFILE . '.');
    }

    public function testTheRuntimeIsScratchAsUid10001WithItsOwnHealthCheck(): void
    {
        $dockerfile = (string) file_get_contents($this->root() . '/' . self::DOCKERFILE);
        preg_match_all('/^FROM\s+(\S+)(?:\s+AS\s+(\S+))?\s*$/mi', $dockerfile, $from, PREG_SET_ORDER);
        $stages = [];
        foreach ($from as $f) {
            $base = $f[1];
            self::assertTrue(
                $base === 'scratch' || isset($stages[$base]) || str_starts_with($base, 'golang:'),
                "Stage base $base is neither scratch, an earlier stage, nor the approved Go image.",
            );
            $stages[$f[2] ?? ''] = $base;
        }
        self::assertSame('scratch', end($from)[1], 'The last stage, the runtime, must be FROM scratch.');
        self::assertSame('runtime', end($from)[2] ?? null);
        self::assertMatchesRegularExpression('/^USER 10001:10001$/m', $dockerfile);
        self::assertMatchesRegularExpression('/CGO_ENABLED=0/', $dockerfile, 'The build must be static.');
        self::assertMatchesRegularExpression('/GOPROXY=off/', $dockerfile, 'Nothing may be downloaded while building.');
        self::assertMatchesRegularExpression('/^HEALTHCHECK .*CMD \["\/mk-mail", "healthcheck"\]$/m', $dockerfile, 'scratch has no shell: the binary checks its own health.');
        $stagesText = $this->stagesText($dockerfile);
        foreach ($stagesText as $name => $text) {
            if ($name !== 'race') {
                self::assertDoesNotMatchRegularExpression('/^(RUN|COPY|ADD) .*(apk|apt-get|curl|wget)\b/mi', $text, "No system package and no download in the $name stage.");
            }
        }
    }

    /**
     * #1143: the race stage is the toolchain with a C compiler for `php bin/test --go-race`, the one stage with system
     * packages, pinned. Nothing is built from it, and nothing in it reaches the binaries or the runtime.
     */
    public function testTheRaceStageIsTheToolchainWithAPinnedCompilerAndNothingIsBuiltFromIt(): void
    {
        $dockerfile = (string) file_get_contents($this->root() . '/' . self::DOCKERFILE);
        preg_match_all('/^FROM\s+(\S+)(?:\s+AS\s+(\S+))?\s*$/mi', $dockerfile, $from, PREG_SET_ORDER);
        $bases = [];
        foreach ($from as $f) {
            $bases[$f[2] ?? ''] = $f[1];
        }
        self::assertSame('toolchain', $bases['race'] ?? null, 'The race stage is built FROM toolchain.');
        self::assertNotContains('race', array_values($bases), 'No stage is built from the race stage.');
        self::assertDoesNotMatchRegularExpression('/--from=race\b/i', $dockerfile, 'Nothing is copied from the race stage.');
        $race = $this->stagesText($dockerfile)['race'];
        preg_match_all('/^RUN\s+(.*)$/mi', $race, $runs);
        self::assertSame(['apk add --no-cache gcc=15.2.0-r5 musl-dev=1.2.6-r3'], $runs[1], 'The race stage adds only gcc and musl-dev, each pinned to a version.');
        self::assertMatchesRegularExpression('/^ENV CGO_ENABLED=1$/m', $race, '-race needs cgo.');
    }

    public function testTheMailserverServicesAreLocalOnlyAndPublishNoPort(): void
    {
        $local = Yaml::parseFile($this->root() . '/compose.local.yml');
        $mk = $local['services']['mk-mail'] ?? null;
        $go = $local['services']['tests-go'] ?? null;
        self::assertIsArray($mk);
        self::assertIsArray($go);

        self::assertSame(['mailserver'], $mk['profiles'] ?? null);
        self::assertSame('runtime', $mk['build']['target'] ?? null);
        self::assertArrayNotHasKey('ports', $mk, 'mk-mail publishes no port; mail ports and their publication are M1 and the owner\'s decision.');
        self::assertTrue($mk['read_only'] ?? false);
        self::assertSame(['ALL'], $mk['cap_drop'] ?? null);
        self::assertContains('no-new-privileges:true', $mk['security_opt'] ?? []);
        self::assertArrayNotHasKey('user', $mk, 'The image sets uid 10001; compose must not override it.');

        self::assertSame(['mailserver'], $go['profiles'] ?? null);
        self::assertSame('toolchain', $go['build']['target'] ?? null);
        self::assertSame('none', $go['network_mode'] ?? null, 'The Go tests run offline.');
        self::assertSame(['./mailserver:/src:ro'], $go['volumes'] ?? null, 'Only the module, read-only.');
        self::assertArrayNotHasKey('ports', $go);

        $race = $local['services']['tests-go-race'] ?? null;
        self::assertIsArray($race);
        self::assertSame(['mailserver'], $race['profiles'] ?? null);
        self::assertSame('race', $race['build']['target'] ?? null);
        self::assertSame('none', $race['network_mode'] ?? null, 'The race run is offline too.');
        self::assertSame(['./mailserver:/src:ro'], $race['volumes'] ?? null, 'Only the module, read-only.');
        self::assertArrayNotHasKey('ports', $race);
    }

    /**
     * Until #646 the production file had no mail server at all. The owner's #646 brief (2026-12-08) puts mk-mail in
     * it, publishing nothing and idle by default: MailServerComposeTest holds those rules. #663 lets a deployment
     * publish the four mail ports through settings, #684 POP3's the same way; #683 and #684 publish CalDAV's,
     * CardDAV's and JMAP's on 127.0.0.1 only. By default each goes to a random port on 127.0.0.1. Still never in
     * production: the Go tests container.
     */
    public function testTheProductionComposeFileHasTheMailServerOnlyAsAnIdleServiceWithoutPorts(): void
    {
        $production = Yaml::parseFile($this->root() . '/docker-compose.yml');
        self::assertArrayNotHasKey('tests-go', $production['services'] ?? []);
        self::assertArrayNotHasKey('tests-go-race', $production['services'] ?? []);
        self::assertArrayHasKey('mk-mail', $production['services'] ?? []);
        foreach ($production['services']['mk-mail']['ports'] ?? [] as $entry) {
            self::assertMatchesRegularExpression('/^(\$\{MK_MAIL_PUBLISH_[A-Z0-9]+:-127\.0\.0\.1:\}:(25|587|465|993|995|110)|127\.0\.0\.1:\$\{MK_MAIL_PUBLISH_[A-Z]+:-\}:(8443|8444|8445))$/', (string) $entry, 'only from a setting, loopback by default');
        }
        self::assertArrayNotHasKey('profiles', $production['services']['mk-mail'], 'Coolify starts every service; idle comes from the settings, not a profile.');
    }

    /** @return array<string, string> each stage's lines by its name, from its FROM to the next */
    private function stagesText(string $dockerfile): array
    {
        $parts = preg_split('/^(?=FROM\s)/mi', $dockerfile) ?: [];
        $stages = [];
        foreach ($parts as $part) {
            if (preg_match('/^FROM\s+\S+(?:\s+AS\s+(\S+))?/i', $part, $m) === 1) {
                $stages[$m[1] ?? ''] = $part;
            }
        }
        return $stages;
    }

    private function toolchainImage(): string
    {
        $dockerfile = (string) file_get_contents($this->root() . '/' . self::DOCKERFILE);
        self::assertSame(1, preg_match('/^FROM\s+(\S+)\s+AS\s+toolchain\s*$/mi', $dockerfile, $m), 'mailserver/Dockerfile has no toolchain stage.');
        return $m[1];
    }

    /** @return list<string> */
    private function files(string $path): array
    {
        if (is_file($path)) {
            return [$path];
        }
        if (!is_dir($path)) {
            return [];
        }
        $files = [];
        $iterator = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator($path, \FilesystemIterator::SKIP_DOTS));
        foreach ($iterator as $file) {
            if ($file->isFile() && !str_contains($file->getPathname(), DIRECTORY_SEPARATOR . 'node_modules' . DIRECTORY_SEPARATOR)) {
                $files[] = $file->getPathname();
            }
        }
        return $files;
    }

    private function root(): string
    {
        return dirname(__DIR__, 2);
    }
}
