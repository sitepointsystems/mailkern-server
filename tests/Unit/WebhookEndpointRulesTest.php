<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Kernel\Failure;
use Mailkern\Webhooks\WebhookEndpointRules;
use Mailkern\Webhooks\WebhookEvents;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

/**
 * Every field of a webhook endpoint: what is accepted, how it is stored, and what is refused with which code.
 * Whether a URL can be reached safely is the SsrfGuard's call (Unit\SsrfGuardTest); these rules only check its
 * shape.
 */
final class WebhookEndpointRulesTest extends TestCase
{
    public function testCreateTrimsAndDefaultsTheDescription(): void
    {
        self::assertSame(
            ['url' => 'https://hooks.example.com/mailkern', 'description' => '', 'event_types' => ['*']],
            WebhookEndpointRules::forCreate(['url' => ' https://hooks.example.com/mailkern ', 'event_types' => ['*']]),
        );
        self::assertSame(
            ['url' => 'https://hooks.example.com/x', 'description' => 'Orders', 'event_types' => ['message.*', 'webhook.test']],
            WebhookEndpointRules::forCreate(['url' => 'https://hooks.example.com/x', 'description' => ' Orders ', 'event_types' => [' message.* ', 'webhook.test']]),
        );
        foreach (WebhookEvents::all() as $type) {
            self::assertSame([$type], WebhookEndpointRules::forCreate(['url' => 'https://hooks.example.com/x', 'event_types' => [$type]])['event_types']);
        }
        self::assertSame(str_repeat('d', 255), WebhookEndpointRules::forCreate(['url' => 'https://h.example/x', 'description' => str_repeat('d', 255), 'event_types' => ['*']])['description']);
        $long = 'https://h.example/' . str_repeat('p', 2000 - 18);
        self::assertSame($long, WebhookEndpointRules::forCreate(['url' => $long, 'event_types' => ['*']])['url']);
    }

    /** @return iterable<string, array{array<string, mixed>, string, string}> */
    public static function refusedCreates(): iterable
    {
        $ok = ['url' => 'https://hooks.example.com/x', 'event_types' => ['*']];
        yield 'no url' => [['event_types' => ['*']], '/url', 'required'];
        yield 'empty url' => [['url' => ' '] + $ok, '/url', 'required'];
        yield 'url not text' => [['url' => 42] + $ok, '/url', 'type'];
        yield 'url too long' => [['url' => 'https://h.example/' . str_repeat('p', 2000)] + $ok, '/url', 'max_length'];
        yield 'url with a space' => [['url' => 'https://h.example/a b'] + $ok, '/url', 'format'];
        yield 'url with a newline' => [['url' => "https://h.example/a\nb"] + $ok, '/url', 'format'];
        yield 'url without a scheme' => [['url' => 'hooks.example.com/x'] + $ok, '/url', 'format'];
        yield 'no event types' => [['url' => 'https://h.example/x'], '/event_types', 'required'];
        yield 'empty event types' => [['event_types' => []] + $ok, '/event_types', 'required'];
        yield 'event types not a list' => [['event_types' => 'message.*'] + $ok, '/event_types', 'type'];
        yield 'event types as an object' => [['event_types' => ['a' => '*']] + $ok, '/event_types', 'type'];
        yield 'unknown type' => [['event_types' => ['message.exploded']] + $ok, '/event_types/0', 'unknown_event'];
        yield 'unknown family' => [['event_types' => ['*', 'contact.*']] + $ok, '/event_types/1', 'unknown_event'];
        yield 'a type that is not text' => [['event_types' => [7]] + $ok, '/event_types/0', 'unknown_event'];
        yield 'a type twice' => [['event_types' => ['message.delivered', 'message.delivered']] + $ok, '/event_types', 'unique'];
        yield 'too many types' => [['event_types' => array_fill(0, 21, '*')] + $ok, '/event_types', 'max_items'];
        yield 'description too long' => [['description' => str_repeat('d', 256)] + $ok, '/description', 'max_length'];
        yield 'description with control characters' => [['description' => "a\tb"] + $ok, '/description', 'format'];
        yield 'the secret is Mailkern\'s' => [['secret' => 'whsec_mine'] + $ok, '/secret', 'unknown_field'];
        yield 'the state is set by paused' => [['state' => 'paused'] + $ok, '/state', 'unknown_field'];
    }

    /** @param array<string, mixed> $input */
    #[DataProvider('refusedCreates')]
    public function testCreateRefuses(array $input, string $pointer, string $code): void
    {
        self::assertSame([$pointer, $code], $this->firstError(static fn () => WebhookEndpointRules::forCreate($input)));
    }

    public function testUpdateTakesEachFieldAndPaused(): void
    {
        self::assertSame([], WebhookEndpointRules::forUpdate([]));
        self::assertSame(['paused' => true], WebhookEndpointRules::forUpdate(['paused' => true]));
        self::assertSame(['paused' => false], WebhookEndpointRules::forUpdate(['paused' => false]));
        self::assertSame(['description' => ''], WebhookEndpointRules::forUpdate(['description' => '']), 'A description can be cleared.');
        self::assertSame(['url' => 'https://h.example/y', 'event_types' => ['message.delivered']], WebhookEndpointRules::forUpdate(['url' => 'https://h.example/y', 'event_types' => ['message.delivered']]));
        self::assertSame(['/paused', 'type'], $this->firstError(static fn () => WebhookEndpointRules::forUpdate(['paused' => 'yes'])));
        self::assertSame(['/event_types', 'required'], $this->firstError(static fn () => WebhookEndpointRules::forUpdate(['event_types' => []])));
        self::assertSame(['/url', 'required'], $this->firstError(static fn () => WebhookEndpointRules::forUpdate(['url' => ''])));
        self::assertSame(['/secret', 'unknown_field'], $this->firstError(static fn () => WebhookEndpointRules::forUpdate(['secret' => 'x'])));
    }

    /** @return array{string, string} the first error's pointer and code */
    private function firstError(callable $fn): array
    {
        try {
            $fn();
        } catch (Failure $e) {
            self::assertSame(422, $e->status);
            $error = $e->extra['errors'][0];
            return [$error['pointer'], $error['code']];
        }
        self::fail('Expected a validation failure.');
    }
}
