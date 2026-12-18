<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Kernel\Failure;
use Mailkern\SesConnections\SesConnectionRules;
use PHPUnit\Framework\TestCase;

/** Every validation rule of SES connection input: each field's accepted and refused values. */
final class SesConnectionRulesTest extends TestCase
{
    private const string KEY = 'AKIAIOSFODNN7EXAMPLE';
    private const string SECRET = 'wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY';

    public function testCreateNeedsOnlyARegionAndNamesTheConnectionAfterIt(): void
    {
        self::assertSame(['region' => 'eu-west-1', 'name' => 'Amazon SES eu-west-1'], SesConnectionRules::forCreate(['region' => 'eu-west-1']));
        self::assertSame(['region' => 'eu-west-1', 'name' => 'Amazon SES eu-west-1'], SesConnectionRules::forCreate(['region' => 'eu-west-1', 'name' => '  ']), 'An empty name counts as not given.');
        self::assertSame(['region' => 'us-east-1', 'name' => 'Production'], SesConnectionRules::forCreate(['region' => 'us-east-1', 'name' => '  Production ']));
    }

    public function testTheKeyPairIsTrimmedAndKeptTogether(): void
    {
        $clean = SesConnectionRules::forCreate(['region' => 'eu-west-1', 'access_key_id' => ' ' . self::KEY . ' ', 'secret_access_key' => self::SECRET . "\n"]);
        self::assertSame(self::KEY, $clean['access_key_id']);
        self::assertSame(self::SECRET, $clean['secret_access_key']);
        self::assertSame(['region' => 'eu-west-1', 'name' => 'Amazon SES eu-west-1'], SesConnectionRules::forCreate(['region' => 'eu-west-1', 'access_key_id' => '', 'secret_access_key' => '']), 'Both empty: the key comes later.');
    }

    /** @return iterable<string, array{array<string, mixed>, string, string}> */
    public static function refusedCreates(): iterable
    {
        yield 'no region' => [[], '/region', 'required'];
        yield 'unknown region' => [['region' => 'mars-north-1'], '/region', 'enum'];
        yield 'region not text' => [['region' => 1], '/region', 'enum'];
        yield 'name too long' => [['region' => 'eu-west-1', 'name' => str_repeat('n', 121)], '/name', 'max_length'];
        yield 'name with a control character' => [['region' => 'eu-west-1', 'name' => "Bad\x07name"], '/name', 'format'];
        yield 'secret without its key id' => [['region' => 'eu-west-1', 'secret_access_key' => self::SECRET], '/access_key_id', 'required'];
        yield 'key id without its secret' => [['region' => 'eu-west-1', 'access_key_id' => self::KEY], '/secret_access_key', 'required'];
        yield 'key id in lower case' => [['region' => 'eu-west-1', 'access_key_id' => strtolower(self::KEY), 'secret_access_key' => self::SECRET], '/access_key_id', 'format'];
        yield 'key id too short' => [['region' => 'eu-west-1', 'access_key_id' => 'AKIA123', 'secret_access_key' => self::SECRET], '/access_key_id', 'format'];
        yield 'key id too long' => [['region' => 'eu-west-1', 'access_key_id' => str_repeat('A', 129), 'secret_access_key' => self::SECRET], '/access_key_id', 'format'];
        yield 'key id not text' => [['region' => 'eu-west-1', 'access_key_id' => 12345678901234567, 'secret_access_key' => self::SECRET], '/access_key_id', 'type'];
        yield 'secret too short' => [['region' => 'eu-west-1', 'access_key_id' => self::KEY, 'secret_access_key' => 'short'], '/secret_access_key', 'format'];
        yield 'secret too long' => [['region' => 'eu-west-1', 'access_key_id' => self::KEY, 'secret_access_key' => str_repeat('s', 129)], '/secret_access_key', 'format'];
        yield 'secret with a space' => [['region' => 'eu-west-1', 'access_key_id' => self::KEY, 'secret_access_key' => 'has a space in it ok'], '/secret_access_key', 'format'];
        yield 'secret not text' => [['region' => 'eu-west-1', 'access_key_id' => self::KEY, 'secret_access_key' => ['x']], '/secret_access_key', 'type'];
        yield 'paused is not taken on create' => [['region' => 'eu-west-1', 'paused' => true], '/paused', 'unknown_field'];
        yield 'unknown field' => [['region' => 'eu-west-1', 'tenant_id' => 'tnt_x'], '/tenant_id', 'unknown_field'];
    }

    /** @param array<string, mixed> $input */
    #[\PHPUnit\Framework\Attributes\DataProvider('refusedCreates')]
    public function testCreateRefuses(array $input, string $pointer, string $code): void
    {
        $errors = $this->errors(static fn () => SesConnectionRules::forCreate($input));
        self::assertContains([$pointer, $code], $errors, json_encode($errors) ?: '');
    }

    public function testNoErrorMessageRepeatsTheSecret(): void
    {
        $secret = 'not long enough';
        try {
            SesConnectionRules::forCreate(['region' => 'eu-west-1', 'access_key_id' => self::KEY, 'secret_access_key' => $secret]);
            self::fail('A short secret must be refused.');
        } catch (Failure $f) {
            self::assertStringNotContainsString($secret, json_encode($f->problem()) ?: '');
        }
    }

    public function testUpdateTakesEachFieldAloneAndTheKeyPairOnlyTogether(): void
    {
        self::assertSame([], SesConnectionRules::forUpdate([]));
        self::assertSame(['name' => 'Renamed'], SesConnectionRules::forUpdate(['name' => 'Renamed']));
        self::assertSame(['region' => 'eu-central-1'], SesConnectionRules::forUpdate(['region' => 'eu-central-1']));
        self::assertSame(['paused' => true], SesConnectionRules::forUpdate(['paused' => true]));
        self::assertSame(['access_key_id' => self::KEY, 'secret_access_key' => self::SECRET], SesConnectionRules::forUpdate(['access_key_id' => self::KEY, 'secret_access_key' => self::SECRET]));
        self::assertSame([], SesConnectionRules::forUpdate(['access_key_id' => '', 'secret_access_key' => '']), 'Empty key fields on the edit form keep the key.');
        self::assertContains(['/secret_access_key', 'required'], $this->errors(static fn () => SesConnectionRules::forUpdate(['access_key_id' => self::KEY])));
        self::assertContains(['/name', 'required'], $this->errors(static fn () => SesConnectionRules::forUpdate(['name' => ''])), 'A connection keeps a name.');
        self::assertContains(['/paused', 'type'], $this->errors(static fn () => SesConnectionRules::forUpdate(['paused' => 'yes'])));
        self::assertContains(['/region', 'enum'], $this->errors(static fn () => SesConnectionRules::forUpdate(['region' => 'nowhere'])));
    }

    /** @return list<array{string, string}> pointer and code of each error */
    private function errors(\Closure $fn): array
    {
        try {
            $fn();
        } catch (Failure $f) {
            self::assertSame(422, $f->status);
            return array_map(static fn (array $e): array => [$e['pointer'], $e['code']], $f->extra['errors']);
        }
        self::fail('Expected a validation failure.');
    }
}
