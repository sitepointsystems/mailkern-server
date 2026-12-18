<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Kernel\Failure;
use Mailkern\Memberships\MembershipRules;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

final class MembershipRulesTest extends TestCase
{
    public function testTheEmailIsNormalisedAndTheRoleDefaultsToMember(): void
    {
        self::assertSame(['email' => 'pat@example.com', 'role' => 'member'], MembershipRules::forCreate(['email' => '  Pat@Example.COM ']));
        self::assertSame(['email' => 'pat@example.com', 'role' => 'owner'], MembershipRules::forCreate(['email' => 'pat@example.com', 'role' => 'owner']));
        self::assertSame(['role' => 'viewer'], MembershipRules::forUpdate(['role' => 'viewer']));
        self::assertSame([], MembershipRules::forUpdate([]));
    }

    public function testANameIsOptionalTrimmedAndAnEmptyOneCountsAsNotGiven(): void
    {
        self::assertSame(['email' => 'pat@example.com', 'role' => 'member', 'name' => 'Pat Person'], MembershipRules::forCreate(['email' => 'pat@example.com', 'name' => '  Pat Person ']));
        self::assertSame(['email' => 'pat@example.com', 'role' => 'member'], MembershipRules::forCreate(['email' => 'pat@example.com', 'name' => '   ']));
        self::assertSame(['email' => 'pat@example.com', 'role' => 'member'], MembershipRules::forCreate(['email' => 'pat@example.com', 'name' => null]));
    }

    /** @return iterable<string, array{0: bool, 1: array<string, mixed>, 2: string, 3: string}> */
    public static function refused(): iterable
    {
        yield 'email missing' => [true, ['role' => 'member'], '/email', 'required'];
        yield 'email not an address' => [true, ['email' => 'pat'], '/email', 'format'];
        yield 'email not text' => [true, ['email' => 7], '/email', 'type'];
        yield 'unknown role' => [true, ['email' => 'pat@example.com', 'role' => 'admin'], '/role', 'enum'];
        yield 'unknown field on create' => [true, ['email' => 'pat@example.com', 'is_operator' => true], '/is_operator', 'unknown_field'];
        yield 'name too long' => [true, ['email' => 'pat@example.com', 'name' => str_repeat('a', 121)], '/name', 'max_length'];
        yield 'name not text' => [true, ['email' => 'pat@example.com', 'name' => 5], '/name', 'type'];
        yield 'name cannot be changed' => [false, ['name' => 'Pat'], '/name', 'unknown_field'];
        yield 'role not text' => [false, ['role' => 1], '/role', 'enum'];
        yield 'email cannot be changed' => [false, ['email' => 'other@example.com'], '/email', 'unknown_field'];
    }

    /** @param array<string, mixed> $input */
    #[DataProvider('refused')]
    public function testEachRuleRefusesWithThePointerAndCode(bool $create, array $input, string $pointer, string $code): void
    {
        try {
            $create ? MembershipRules::forCreate($input) : MembershipRules::forUpdate($input);
            self::fail('Expected a validation failure.');
        } catch (Failure $f) {
            self::assertSame(422, $f->status);
            self::assertContains(['pointer' => $pointer, 'code' => $code], array_map(static fn (array $e): array => ['pointer' => $e['pointer'], 'code' => $e['code']], $f->extra['errors']));
        }
    }
}
