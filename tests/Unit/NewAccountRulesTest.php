<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Kernel\Failure;
use Mailkern\Users\User;
use Mailkern\Users\UserRules;
use PHPUnit\Framework\TestCase;

/**
 * Accounts created by "Add member": the password that can never match (accounts from before initial
 * passwords), which accounts are still awaiting their owner's password, and the rules for the first one.
 */
final class NewAccountRulesTest extends TestCase
{
    private static function user(string $hash, ?string $lastSignIn = null, bool $mustChange = false): User
    {
        return new User(1, 'usr_01JDZZZZZZZZZZZZZZZZZZZZZZ', 'pat@example.com', 'Pat Person', $hash, false, 'system', $lastSignIn, 1, '2026-12-03 10:00:00.000', 'op', '2026-12-03 10:00:00.000', null, null, $mustChange);
    }

    public function testTheUnusableHashNeverMatchesAnyPasswordAndDiffersEachTime(): void
    {
        $hash = User::unusablePasswordHash();
        self::assertStringStartsWith(User::UNSET_PASSWORD, $hash);
        self::assertNotSame($hash, User::unusablePasswordHash());
        foreach (['', $hash, substr($hash, strlen(User::UNSET_PASSWORD)), 'password', User::UNSET_PASSWORD] as $guess) {
            self::assertFalse(password_verify($guess, $hash), "password_verify matched \"$guess\"");
        }
        self::assertSame(['algo' => null, 'algoName' => 'unknown', 'options' => []], password_get_info($hash));
    }

    public function testAnAccountAwaitsItsOwnersPasswordOnlyOnAnInitialPasswordOrUnsetAndUnused(): void
    {
        $initial = password_hash('AAAA-BBBB-CCCC-DDDD-EEEE', PASSWORD_ARGON2ID);
        self::assertTrue(self::user($initial, null, true)->awaitingOwnPassword());
        self::assertTrue(self::user($initial, '2026-12-03 11:00:00.000', true)->awaitingOwnPassword(), 'signed in on the initial password, not yet chosen');
        self::assertTrue(self::user(User::unusablePasswordHash())->awaitingOwnPassword(), 'from before initial passwords');
        self::assertFalse(self::user(User::unusablePasswordHash())->hasPassword());
        self::assertFalse(self::user(User::unusablePasswordHash(), '2026-12-03 11:00:00.000')->awaitingOwnPassword());
        $real = self::user(password_hash('a long enough password', PASSWORD_ARGON2ID));
        self::assertTrue($real->hasPassword());
        self::assertFalse($real->awaitingOwnPassword(), 'an account with its own password counts as in use');
        self::assertSame(true, self::user($initial, null, true)->toApi()['must_change_password']);
    }

    public function testTheChosenPasswordFollowsTheUsualRulesAndIsNotTheInitialOne(): void
    {
        $user = self::user(password_hash('AAAA-BBBB-CCCC-DDDD-EEEE', PASSWORD_ARGON2ID), null, true);
        self::assertSame(['password' => 'correct horse battery'], UserRules::forChosenPassword(['password' => 'correct horse battery'], $user));
        foreach ([
            [[], 'required'],
            [['password' => 'short'], 'min_length'],
            [['password' => 'pat@example.com'], 'weak'],
            [['password' => 'AAAA-BBBB-CCCC-DDDD-EEEE'], 'same'],
            [['password' => 'correct horse battery', 'current_password' => 'x'], 'unknown_field'],
        ] as [$input, $code]) {
            try {
                UserRules::forChosenPassword($input, $user);
                self::fail('Expected a refusal with ' . $code);
            } catch (Failure $f) {
                self::assertContains($code, array_column($f->extra['errors'], 'code'));
            }
        }
    }

    public function testTheFirstPasswordFollowsTheUsualRules(): void
    {
        $user = self::user(User::unusablePasswordHash());
        self::assertSame(['password' => 'correct horse battery'], UserRules::forSetPassword(['password' => 'correct horse battery'], $user));
        foreach ([
            [[], 'required'],
            [['password' => 'short'], 'min_length'],
            [['password' => str_repeat('x', 12)], 'weak'],
            [['password' => 'pat@example.com'], 'weak'],
            [['password' => 'correct horse battery', 'is_operator' => true], 'unknown_field'],
        ] as [$input, $code]) {
            try {
                UserRules::forSetPassword($input, $user);
                self::fail('Expected a refusal with ' . $code);
            } catch (Failure $f) {
                self::assertContains($code, array_column($f->extra['errors'], 'code'));
            }
        }
    }
}
