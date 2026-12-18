<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Kernel\Config;
use Mailkern\Kernel\Services;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;
use Symfony\Component\Yaml\Yaml;

/**
 * Work item #290: the worker and the scheduler get PUBLIC_URL from the compose files, so the scheduled check of
 * an SES connection (ConnectionRefreshTask) subscribes its feedback topic when PUBLIC_URL is set, and not when it
 * is empty, as in a container that has no domain from Coolify. Each case builds Services the way a container
 * does, from environment values only, and runs its scheduler.
 */
final class PublicUrlSubscriptionTest extends AppTestCase
{
    use SendingFixtures;

    public function testTheScheduledCheckSubscribesWhenPublicUrlIsSet(): void
    {
        [$container, $connectionId] = $this->containerWith(['PUBLIC_URL' => 'https://app.mailkern.example']);
        $container->scheduler()->tick($this->clock->now());

        $connection = $container->sesConnectionRepository()->byId($connectionId);
        self::assertSame('pending_confirmation', $connection?->feedbackSubscription());
        self::assertSame(['https://app.mailkern.example/v1/feedback/ses/' . $connection?->feedbackToken], $this->subscribedEndpoints($container));
    }

    public function testABareHostNameAsCoolifyGivesItWorksToo(): void
    {
        [$container] = $this->containerWith(['PUBLIC_URL' => 'app.mailkern.example']);
        $container->scheduler()->tick($this->clock->now());
        self::assertCount(1, $this->subscribedEndpoints($container));
        self::assertStringStartsWith('https://app.mailkern.example/v1/feedback/ses/', $this->subscribedEndpoints($container)[0]);
    }

    public function testTheScheduledCheckDoesNotSubscribeWhenPublicUrlIsEmpty(): void
    {
        [$container, $connectionId] = $this->containerWith(['PUBLIC_URL' => '']);
        $container->scheduler()->tick($this->clock->now());

        self::assertSame('not_subscribed', $container->sesConnectionRepository()->byId($connectionId)?->feedbackSubscription());
        self::assertSame([], $this->subscribedEndpoints($container));
        self::assertSame('2026-12-03 14:00:00.000', $container->sesConnectionRepository()->byId($connectionId)?->lastCheckedAt, 'it was checked all the same');
    }

    /** Both compose files pass PUBLIC_URL, empty by default, to web, worker and scheduler. */
    public function testBothComposeFilesPassPublicUrlToEveryAppContainer(): void
    {
        $root = dirname(__DIR__, 2);
        foreach (['docker-compose.yml', 'compose.local.yml'] as $file) {
            self::assertStringContainsString('PUBLIC_URL: ${PUBLIC_URL:-}', (string) file_get_contents("$root/$file"), $file);
            $compose = Yaml::parseFile("$root/$file", Yaml::PARSE_CUSTOM_TAGS);
            foreach (['web', 'worker', 'scheduler'] as $service) {
                self::assertArrayHasKey('PUBLIC_URL', (array) ($compose['services'][$service]['environment'] ?? []), "$file: $service");
            }
        }
    }

    /**
     * A tenant ready to send (its connection created without a public address, so not subscribed), two hours
     * on, and Services built from the environment plus $env, without the web container's Coolify variables.
     *
     * @param array<string, string> $env
     * @return array{0: Services, 1: int}
     */
    private function containerWith(array $env): array
    {
        $setup = $this->readyToSend($this->tenant('mailkern-acme'));
        self::assertSame('not_subscribed', $this->services->sesConnectionRepository()->byId($setup['connection_id'])?->feedbackSubscription());
        $this->clock->advance('PT2H');

        $values = [];
        foreach (getenv() as $name => $value) {
            if (!str_starts_with((string) $name, 'SERVICE_')) {
                $values[(string) $name] = (string) $value;
            }
        }
        $container = new Services(Config::fromArray($env + $values), $this->clock);
        $container->useSesApis(RecordingSesClient::scripted());
        $container->useDnsResolver(FakeDnsResolver::scripted());
        return [$container, $setup['connection_id']];
    }

    /** @return list<string> the endpoints SNS was asked to subscribe */
    private function subscribedEndpoints(Services $container): array
    {
        $apis = $container->sesApis();
        self::assertInstanceOf(RecordingSesClient::class, $apis);
        return array_values(array_map(static fn (array $c): string => (string) $c['args']['Endpoint'], array_filter($apis->calls, static fn (array $c): bool => $c['operation'] === 'Subscribe')));
    }
}
