<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\ApiKeys\ApiKeyRules;
use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

final class ApiKeyRulesTest extends TestCase
{
    private \DateTimeImmutable $now;

    protected function setUp(): void
    {
        $this->now = new \DateTimeImmutable('2026-12-03 12:00:00', new \DateTimeZone('UTC'));
    }

    public function testDefaultsAreTheReadScopesAndNoExpiry(): void
    {
        $clean = ApiKeyRules::forCreate(['name' => 'CI'], Actor::system(), $this->now);
        self::assertSame(['name' => 'CI', 'scopes' => Scope::DEFAULT, 'expires_at' => null, 'domains' => null], $clean, 'A key sends from every domain of its tenant unless it is restricted.');
        foreach ($clean['scopes'] as $scope) {
            self::assertFalse(Scope::isDelete($scope), 'No key gets a delete scope by default.');
        }
    }

    public function testAnExpiryIsStoredInUtc(): void
    {
        $clean = ApiKeyRules::forCreate(['name' => 'CI', 'expires_at' => '2027-01-31T13:00:00+01:00'], Actor::system(), $this->now);
        self::assertSame('2027-01-31 12:00:00.000', $clean['expires_at']);
    }

    /** @return iterable<string, array{0: array<string, mixed>, 1: string, 2: string}> */
    public static function refused(): iterable
    {
        yield 'name missing' => [[], '/name', 'required'];
        yield 'name too long' => [['name' => str_repeat('k', 121)], '/name', 'max_length'];
        yield 'scopes not a list' => [['name' => 'k', 'scopes' => 'api_keys:read'], '/scopes', 'type'];
        yield 'unknown scope' => [['name' => 'k', 'scopes' => ['api_keys:read', 'everything']], '/scopes/1', 'enum'];
        yield 'scope twice' => [['name' => 'k', 'scopes' => ['audit:read', 'audit:read']], '/scopes', 'unique'];
        yield 'expiry malformed' => [['name' => 'k', 'expires_at' => 'tomorrow'], '/expires_at', 'format'];
        yield 'expiry in the past' => [['name' => 'k', 'expires_at' => '2026-12-03T11:59:59Z'], '/expires_at', 'past'];
        yield 'unknown field' => [['name' => 'k', 'secret' => 'mine'], '/secret', 'unknown_field'];
        yield 'domains not a list' => [['name' => 'k', 'domains' => 'dom_01JEXAMP1E0000000000000000'], '/domains', 'type'];
        yield 'domain id malformed' => [['name' => 'k', 'domains' => ['example.com']], '/domains/0', 'format'];
        yield 'domain twice' => [['name' => 'k', 'domains' => ['dom_01JEXAMP1E0000000000000000', 'dom_01JEXAMP1E0000000000000000']], '/domains', 'unique'];
    }

    #[DataProvider('refused')]
    public function testEachRuleRefusesWithThePointerAndCode(array $input, string $pointer, string $code): void
    {
        $this->assertRefused(fn () => ApiKeyRules::forCreate($input, Actor::system(), $this->now), $pointer, $code);
    }

    public function testAKeyCannotGrantAScopeItDoesNotHold(): void
    {
        $key = Actor::apiKey(7, 'key_01JEXAMPLE0000000000000000', 'reader', 1, 'tnt_01JEXAMPLE0000000000000000', [Scope::API_KEYS_READ, Scope::API_KEYS_WRITE]);
        $this->assertRefused(fn () => ApiKeyRules::forCreate(['name' => 'k', 'scopes' => [Scope::API_KEYS_DELETE]], $key, $this->now), '/scopes', 'scope_escalation');
        $this->assertRefused(fn () => ApiKeyRules::forUpdate(['scopes' => [Scope::AUDIT_READ]], $key, $this->now), '/scopes', 'scope_escalation');
        self::assertSame([Scope::API_KEYS_READ], ApiKeyRules::forCreate(['name' => 'k', 'scopes' => [Scope::API_KEYS_READ]], $key, $this->now)['scopes']);
        self::assertSame([Scope::API_KEYS_READ], ApiKeyRules::forCreate(['name' => 'k'], $key, $this->now)['scopes'], 'Defaults are limited to what the creating key holds.');
    }

    public function testAnUpdateCanClearTheExpiry(): void
    {
        self::assertSame(['expires_at' => null], ApiKeyRules::forUpdate(['expires_at' => null], Actor::system(), $this->now));
        self::assertSame(['domains' => null], ApiKeyRules::forUpdate(['domains' => null], Actor::system(), $this->now), 'null lifts the domain restriction.');
        self::assertSame(['domains' => []], ApiKeyRules::forUpdate(['domains' => []], Actor::system(), $this->now), 'An empty list is a restriction to no domain.');
    }

    private function assertRefused(callable $fn, string $pointer, string $code): void
    {
        try {
            $fn();
            self::fail('Expected a validation failure.');
        } catch (Failure $f) {
            self::assertContains(['pointer' => $pointer, 'code' => $code], array_map(static fn (array $e): array => ['pointer' => $e['pointer'], 'code' => $e['code']], $f->extra['errors']), json_encode($f->extra['errors']));
        }
    }
}
