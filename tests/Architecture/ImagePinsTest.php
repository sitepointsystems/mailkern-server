<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use Mailkern\Testing\ImagePins;
use PHPUnit\Framework\TestCase;
use Symfony\Component\Yaml\Yaml;

/** No base image, service image or workflow action of this repository can change without a change here (PKG-1). */
final class ImagePinsTest extends TestCase
{
    private const string ROOT = __DIR__ . '/../..';

    public function testEveryImageAndActionIsPinnedAndTheFilesAgree(): void
    {
        // .dockerignore must let the workflows into the test image: without them their actions go unchecked.
        self::assertContains('actions/checkout', array_column(ImagePins::references(self::ROOT), 'name'));
        self::assertSame([], ImagePins::problems(self::ROOT));
    }

    public function testEveryServiceImageTheComposeFilesHoldIsRead(): void
    {
        $read = array_map(
            static fn (array $ref): string => $ref['name'] . '@' . $ref['pin'],
            ImagePins::references(self::ROOT),
        );
        foreach (['docker-compose.yml', 'compose.local.yml', 'docker/clamav/compose.check.yml'] as $file) {
            foreach (Yaml::parseFile(self::ROOT . "/$file", Yaml::PARSE_CUSTOM_TAGS)['services'] as $name => $service) {
                if (isset($service['image']) && !isset($service['build'])) {
                    self::assertContains($service['image'], $read, "$file: $name");
                }
            }
        }
    }

    public function testTheTestsRunOnTheDatabaseAndRedisOfProduction(): void
    {
        $production = Yaml::parseFile(self::ROOT . '/docker-compose.yml')['services'];
        $local = Yaml::parseFile(self::ROOT . '/compose.local.yml', Yaml::PARSE_CUSTOM_TAGS)['services'];

        foreach (['mariadb', 'redis'] as $service) {
            self::assertSame($production[$service]['image'], $local[$service]['image'], $service);
        }
    }
}
