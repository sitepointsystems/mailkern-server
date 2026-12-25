<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use PHPUnit\Framework\TestCase;
use Symfony\Component\Yaml\Yaml;

/**
 * #2083: everything bin/test starts carries its end time in the label nexus.test.until. The value is empty unless
 * bin/test set it, so the local stack, the demo and bin/proof carry no mark and the Docker cleanup leaves them.
 */
final class TestRunMarkTest extends TestCase
{
    private const array MARK = ['nexus.test.until' => '${MAILKERN_TEST_UNTIL:-}'];

    /** What bin/test starts: the services it names and those they depend on. */
    private const array STARTED = ['clamav-e2e', 'dev-cert', 'mailserver-e2e', 'mariadb', 'mk-mail', 'mk-mail-e2e', 'redis', 'tests', 'tests-go', 'tests-go-race'];

    public function testEveryServiceAndNetworkOfARunCarriesTheMark(): void
    {
        $compose = self::compose('compose.local.yml');
        foreach (self::STARTED as $name) {
            self::assertSame(self::MARK, $compose['services'][$name]['labels'] ?? null, $name);
            foreach (array_keys((array) ($compose['services'][$name]['depends_on'] ?? [])) as $dependency) {
                self::assertContains($dependency, self::STARTED, "$name starts $dependency too");
            }
        }
        foreach (['default', 'mail-e2e'] as $network) {
            self::assertSame(self::MARK, $compose['networks'][$network]['labels'] ?? null, $network);
        }
        self::assertSame(self::MARK, self::compose('docker/clamav/compose.check.yml')['services']['clamav']['labels'] ?? null);
    }

    public function testOnlyBinTestGivesTheMarkAValue(): void
    {
        $root = dirname(__DIR__, 2);
        foreach (['bin/proof', 'compose.local.yml', 'docker-compose.yml', '.env.example'] as $file) {
            if (is_file("$root/$file")) { // .env.* is not in the test image
                self::assertDoesNotMatchRegularExpression('/MAILKERN_TEST_UNTIL\s*=|MARK_VARIABLE/', (string) file_get_contents("$root/$file"), $file);
            }
        }
        self::assertStringContainsString('putenv(TestRunLimit::MARK_VARIABLE', (string) file_get_contents("$root/bin/test"));
    }

    /** @return array<string, mixed> */
    private static function compose(string $file): array
    {
        return (array) Yaml::parseFile(dirname(__DIR__, 2) . '/' . $file);
    }
}
