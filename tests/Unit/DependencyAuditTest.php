<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Testing\DependencyAudit;
use PHPUnit\Framework\TestCase;

/** The dependency audit (PKG-2), with the answers of composer and npm scripted: no test asks an advisory service. */
final class DependencyAuditTest extends TestCase
{
    private const string TODAY = '2026-12-27';
    private const string NPM_CLEAN = '{"vulnerabilities": {}, "metadata": {}}';
    private const string COMPOSER_CLEAN = '{"advisories": [], "abandoned": []}';

    private string $root;

    protected function setUp(): void
    {
        $this->root = sys_get_temp_dir() . '/mailkern-audit-' . bin2hex(random_bytes(4));
        mkdir($this->root);
        file_put_contents($this->root . '/composer.lock', json_encode(['packages' => [['name' => 'example/repo', 'version' => 'v1.2.0']]]));
    }

    protected function tearDown(): void
    {
        array_map(unlink(...), glob($this->root . '/*') ?: []);
        rmdir($this->root);
    }

    public function testAHighFaultWithAFixFails(): void
    {
        foreach (['high', 'critical'] as $severity) {
            [$code, $output] = $this->audit(self::composer($severity));
            self::assertSame(DependencyAudit::FAILED, $code, $output);
            self::assertStringContainsString('FAIL composer example/repo: PKSA-1111', $output);
            [$code, $output] = $this->audit(npm: self::npm($severity, true));
            self::assertSame(DependencyAudit::FAILED, $code, $output);
            self::assertStringContainsString('FAIL npm example-package: GHSA-aaaa-bbbb-cccc', $output);
        }
    }

    public function testALowerOrUnratedFaultIsShownAndDoesNotFail(): void
    {
        foreach (['low', 'medium', null] as $severity) {
            [$code, $output] = $this->audit(self::composer($severity));
            self::assertSame(DependencyAudit::PASSED, $code, $output);
            self::assertStringContainsString('shown composer example/repo', $output);
        }
        [$code, $output] = $this->audit(npm: self::npm('moderate', true));
        self::assertSame(DependencyAudit::PASSED, $code, $output);
        self::assertStringContainsString('shown npm example-package', $output);
    }

    public function testAHighFaultWithoutAFixIsShownAndDoesNotFail(): void
    {
        [$code, $output] = $this->audit(self::composer('high', '>=1.0'));
        self::assertSame(DependencyAudit::PASSED, $code, $output);
        self::assertStringContainsString('(no fix yet)', $output);
        [$code, $output] = $this->audit(npm: self::npm('high', false));
        self::assertSame(DependencyAudit::PASSED, $code, $output);
        self::assertStringContainsString('(no fix yet)', $output);
    }

    public function testWhatCountsAsAFix(): void
    {
        $released = ['v1.1.0', 'v1.2.0', 'v1.3.0', 'v2.0.0-RC1'];
        self::assertTrue(DependencyAudit::hasFix('v1.2.0', '>=1.0,<1.3.0', $released));
        self::assertTrue(DependencyAudit::hasFix('v1.2.0', '>=1.0,<=1.2', $released), '1.2 and 1.2.0 are the same version');
        self::assertFalse(DependencyAudit::hasFix('v1.2.0', '>=1.0,<=1.3.0', $released), 'only a release candidate is newer');
        self::assertFalse(DependencyAudit::hasFix('v1.2.0', '<1.0|>=1.1,<3', $released));
        self::assertTrue(DependencyAudit::hasFix('v1.2.0', 'something else', $released), 'what cannot be read fails');
        self::assertTrue(DependencyAudit::hasFix('dev-main', '<9', $released));
    }

    public function testAnExceptionHoldsThroughItsEndDateAndNoLonger(): void
    {
        foreach (['PKSA-1111', 'CVE-2026-0001', 'GHSA-dddd-eeee-ffff'] as $id) {
            $this->except("# a comment\n$id " . self::TODAY . " the faulty function is not called\n");
            [$code, $output] = $this->audit(self::composer('high'));
            self::assertSame(DependencyAudit::PASSED, $code, $output);
            self::assertStringContainsString('excepted composer example/repo', $output);
        }
        $this->except("PKSA-1111 2026-12-26 the faulty function is not called\n");
        [$code, $output] = $this->audit(self::composer('high'));
        self::assertSame(DependencyAudit::FAILED, $code, $output);
        self::assertStringContainsString('its exception ended 2026-12-26', $output);
    }

    public function testAnExceptionWithoutADateOrAReasonFails(): void
    {
        foreach (['PKSA-1111', 'PKSA-1111 2027-01-31', 'PKSA-1111 2027-02-30 reason', 'PKSA-1111 never reason'] as $line) {
            $this->except($line);
            [$code, $output] = $this->audit();
            self::assertSame(DependencyAudit::FAILED, $code, $line);
            self::assertStringContainsString('line 1 is not', $output);
        }
    }

    public function testAnIgnoreInComposerJsonDoesNotHideAFault(): void
    {
        $report = json_decode(self::composer('high')[0], true);
        [$code, $output] = $this->audit([(string) json_encode(['advisories' => [], 'ignored-advisories' => $report['advisories']]), 0]);
        self::assertSame(DependencyAudit::FAILED, $code, $output);
    }

    public function testAnAuditThatCannotBeDoneIsNeverClean(): void
    {
        $unreachable = [
            ['', 100],
            ['', -1],
            ['{"advisories": [], "unreachable-repositories": ["https://repo.example.com"]}', 0],
            [self::COMPOSER_CLEAN, 100],
        ];
        foreach ($unreachable as $answer) {
            [$code, $output] = $this->audit($answer);
            self::assertSame(DependencyAudit::UNAUDITED, $code, $output);
            self::assertStringContainsString('NOT AUDITED composer', $output);
            self::assertStringContainsString('status=unaudited', $output);
        }
        [$code, $output] = $this->audit(npm: ['{"message": "request failed", "error": {}}', 1]);
        self::assertSame(DependencyAudit::UNAUDITED, $code, $output);
        self::assertStringContainsString('NOT AUDITED npm', $output);

        [$code, $output] = $this->audit(self::composer('high'), released: static fn (string $p): array => throw new \RuntimeException('no answer'));
        self::assertSame(DependencyAudit::UNAUDITED, $code, $output);

        [$code, $output] = $this->audit(self::composer('high'), ['', 1]);
        self::assertSame(DependencyAudit::FAILED, $code, 'a found fault stays a failure');
    }

    public function testACleanAnswerPassesAlsoWithAnAbandonedPackage(): void
    {
        [$code, $output] = $this->audit();
        self::assertSame(DependencyAudit::PASSED, $code, $output);
        self::assertStringContainsString('MAILKERN-AUDIT: status=passed findings=0', $output);
        [$code, $output] = $this->audit(['{"advisories": [], "abandoned": {"example/repo": null}}', 2]);
        self::assertSame(DependencyAudit::PASSED, $code, $output);
    }

    public function testTheRepositorysExceptionsFileIsReadable(): void
    {
        [, $invalid] = DependencyAudit::exceptions((string) file_get_contents(dirname(__DIR__, 2) . '/' . DependencyAudit::EXCEPTIONS));
        self::assertSame([], $invalid);
    }

    /** The mail server uses the standard library only, so there is nothing of Go's to audit. */
    public function testNoGoModuleIsAddedWithoutAnAuditForIt(): void
    {
        $mod = (string) file_get_contents(dirname(__DIR__, 2) . '/mailserver/go.mod');
        self::assertStringContainsString("\nmodule ", "\n$mod");
        self::assertDoesNotMatchRegularExpression('/^\s*require\b/m', $mod, 'A Go module was added: add its audit (govulncheck) to bin/dependency-audit and change this test.');
    }

    /**
     * @param array{string, int}|null $composer
     * @param array{string, int}|null $npm
     * @return array{int, string}
     */
    private function audit(?array $composer = null, ?array $npm = null, ?\Closure $released = null): array
    {
        [$code, $lines] = DependencyAudit::run(
            $this->root,
            static fn (): array => $composer ?? [self::COMPOSER_CLEAN, 0],
            static fn (): array => $npm ?? [self::NPM_CLEAN, 0],
            $released ?? static fn (string $package): array => ['v1.2.0', 'v1.2.1'],
            self::TODAY,
        );
        return [$code, implode("\n", $lines)];
    }

    private function except(string $text): void
    {
        file_put_contents($this->root . '/' . DependencyAudit::EXCEPTIONS, $text);
    }

    /** @return array{string, int} */
    private static function composer(?string $severity, string $affected = '>=1.0,<1.2.1'): array
    {
        return [(string) json_encode(['advisories' => ['example/repo' => [[
            'advisoryId' => 'PKSA-1111', 'cve' => 'CVE-2026-0001', 'severity' => $severity, 'title' => 'An example fault',
            'affectedVersions' => $affected, 'sources' => [['name' => 'GitHub', 'remoteId' => 'GHSA-dddd-eeee-ffff']],
        ]]]]), 1];
    }

    /** @return array{string, int} */
    private static function npm(string $severity, bool $fix): array
    {
        return [(string) json_encode(['vulnerabilities' => [
            'example-package' => ['fixAvailable' => $fix, 'via' => [['source' => 1, 'severity' => $severity, 'title' => 'An example fault', 'url' => 'https://example.com/advisories/GHSA-aaaa-bbbb-cccc']]],
            'example-parent' => ['fixAvailable' => $fix, 'via' => ['example-package']],
        ], 'metadata' => (object) []]), 1];
    }
}
