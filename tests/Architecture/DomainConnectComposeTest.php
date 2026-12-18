<?php

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use PHPUnit\Framework\TestCase;
use Symfony\Component\Yaml\Yaml;

/**
 * The production compose file passes the Connect your DNS settings (work item #624, docs/DOMAIN-CONNECT-OWNER-STEPS.md)
 * with empty defaults, so production behaves as before until the owner sets them in Coolify. The signing key goes to
 * the web container only; the mail host names go to every app container, so the scheduler's hourly DNS check judges
 * the same records as the web's "Check now".
 */
final class DomainConnectComposeTest extends TestCase
{
    public function testTheSettingsArePassedWithEmptyDefaultsToTheRightContainers(): void
    {
        $file = dirname(__DIR__, 2) . '/docker-compose.yml';
        $text = (string) file_get_contents($file);
        foreach (['DOMAIN_CONNECT_PRIVATE_KEY', 'DOMAIN_CONNECT_KEY_ID', 'MAILSERVER_MX_HOST', 'MAILSERVER_CLIENT_HOST'] as $name) {
            self::assertSame(1, substr_count($text, "$name: \${{$name}:-}"), "$name is passed once, with an empty default");
        }
        $compose = Yaml::parseFile($file, Yaml::PARSE_CUSTOM_TAGS);
        foreach (['web', 'worker', 'scheduler'] as $service) {
            $env = (array) ($compose['services'][$service]['environment'] ?? []);
            foreach (['MAILSERVER_MX_HOST', 'MAILSERVER_CLIENT_HOST'] as $name) {
                self::assertArrayHasKey($name, $env, "$service: $name");
            }
            foreach (['DOMAIN_CONNECT_PRIVATE_KEY', 'DOMAIN_CONNECT_KEY_ID'] as $name) {
                self::assertSame($service === 'web', array_key_exists($name, $env), "$service: $name only on web");
            }
        }
    }
}
