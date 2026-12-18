<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Kernel\Failure;
use Mailkern\Users\User;
use Mailkern\Users\UserRules;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

final class UserRulesTest extends TestCase
{
    private const array VALID = ['email' => 'Ada@Example.com', 'name' => 'Ada', 'password' => 'a long enough secret'];

    public function testAValidUserHasItsEmailLowercased(): void
    {
        $clean = UserRules::forCreate(self::VALID + ['is_operator' => true, 'theme' => 'dark']);
        self::assertSame('ada@example.com', $clean['email']);
        self::assertTrue($clean['is_operator']);
        self::assertSame('dark', $clean['theme']);
    }

    public function testThePasswordMayBeLeftOutForAnInitialPassword(): void
    {
        // Work item #334: without a password Mailkern makes an initial password (UserService::createAccount).
        self::assertArrayNotHasKey('password', UserRules::forCreate(array_diff_key(self::VALID, ['password' => 1])));
    }

    /** @return iterable<string, array{0: array<string, mixed>, 1: string, 2: string}> */
    public static function refusedCreates(): iterable
    {
        yield 'email missing' => [array_diff_key(self::VALID, ['email' => 1]), '/email', 'required'];
        yield 'email malformed' => [['email' => 'not-an-address'] + self::VALID, '/email', 'format'];
        yield 'email too long' => [['email' => str_repeat('a', 250) . '@x.io'] + self::VALID, '/email', 'format'];
        yield 'name missing' => [array_diff_key(self::VALID, ['name' => 1]), '/name', 'required'];
        yield 'name too long' => [['name' => str_repeat('n', 121)] + self::VALID, '/name', 'max_length'];
        yield 'password too short' => [['password' => 'elevenchars'] + self::VALID, '/password', 'min_length'];
        yield 'password too long' => [['password' => str_repeat('p', 201)] + self::VALID, '/password', 'max_length'];
        yield 'password one repeated character' => [['password' => str_repeat('x', 14)] + self::VALID, '/password', 'weak'];
        yield 'password is the e-mail address' => [['email' => 'longname@example.com', 'password' => 'LongName@Example.com'] + self::VALID, '/password', 'weak'];
        yield 'password is the name' => [['name' => 'A very long name', 'password' => 'a very long name'] + self::VALID, '/password', 'weak'];
        yield 'operator flag not a boolean' => [['is_operator' => 'yes'] + self::VALID, '/is_operator', 'type'];
        yield 'unknown theme' => [['theme' => 'blue'] + self::VALID, '/theme', 'enum'];
        yield 'unknown field' => [['role' => 'admin'] + self::VALID, '/role', 'unknown_field'];
    }

    #[DataProvider('refusedCreates')]
    public function testEachRuleRefusesWithThePointerAndCode(array $input, string $pointer, string $code): void
    {
        $this->assertRefused(static fn () => UserRules::forCreate($input), $pointer, $code);
    }

    public function testAProfileChangeOfPasswordNeedsTheRightCurrentPassword(): void
    {
        $user = $this->user('old password value');
        $this->assertRefused(static fn () => UserRules::forProfile(['password' => 'a brand new secret'], $user), '/current_password', 'required');
        $this->assertRefused(static fn () => UserRules::forProfile(['password' => 'a brand new secret', 'current_password' => 'wrong'], $user), '/current_password', 'mismatch');
        $clean = UserRules::forProfile(['password' => 'a brand new secret', 'current_password' => 'old password value'], $user);
        self::assertSame('a brand new secret', $clean['password']);
    }

    public function testAProfileCannotChangeTheEmailOrTheOperatorFlag(): void
    {
        $user = $this->user('old password value');
        $this->assertRefused(static fn () => UserRules::forProfile(['email' => 'new@example.com'], $user), '/email', 'unknown_field');
        $this->assertRefused(static fn () => UserRules::forProfile(['is_operator' => true], $user), '/is_operator', 'unknown_field');
    }

    public function testAnOperatorEditChecksANewPasswordAgainstTheStoredEmail(): void
    {
        $user = $this->user('old password value');
        $this->assertRefused(static fn () => UserRules::forUpdate(['password' => 'someone@example.com'], $user), '/password', 'weak');
        self::assertSame(['name' => 'New name'], UserRules::forUpdate(['name' => 'New name'], $user));
    }

    private function user(string $password): User
    {
        return new User(1, 'usr_01JEXAMPLE0000000000000000', 'someone@example.com', 'Someone', password_hash($password, PASSWORD_ARGON2ID), false, 'system', null, 1, '2026-12-03 12:00:00.000', 'system', '2026-12-03 12:00:00.000', null, null);
    }

    private function assertRefused(callable $fn, string $pointer, string $code): void
    {
        try {
            $fn();
            self::fail('Expected a validation failure.');
        } catch (Failure $f) {
            self::assertSame(422, $f->status);
            self::assertContains(['pointer' => $pointer, 'code' => $code], array_map(static fn (array $e): array => ['pointer' => $e['pointer'], 'code' => $e['code']], $f->extra['errors']), json_encode($f->extra['errors']));
        }
    }
}
