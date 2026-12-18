<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Auth\InitialPassword;
use Mailkern\Users\User;
use Mailkern\Users\UserRules;
use PHPUnit\Framework\TestCase;

/** The generated initial password of an account made by "Add member" (docs/PLAN.md, R2a and decision 13). */
final class InitialPasswordTest extends TestCase
{
    public function testItIsTwentyCharactersInFiveGroupsWithoutLookAlikes(): void
    {
        for ($i = 0; $i < 200; $i++) {
            $password = InitialPassword::generate();
            self::assertMatchesRegularExpression(InitialPassword::PATTERN, $password);
            self::assertSame(24, strlen($password), 'five groups of four and four dashes');
            self::assertSame(0, preg_match('/[0O1Il]/', $password), "a look-alike character in $password");
            self::assertSame(20, strlen(str_replace('-', '', $password)));
        }
    }

    public function testTheAlphabetIsLargeEnoughAndHasNoLookAlikes(): void
    {
        $alphabet = InitialPassword::ALPHABET;
        self::assertSame(strlen($alphabet), count(array_unique(str_split($alphabet))), 'no character twice');
        foreach (str_split('0O1Il') as $lookAlike) {
            self::assertStringNotContainsString($lookAlike, $alphabet);
        }
        // log2(57^20) is about 116.7 bits.
        self::assertGreaterThan(110, InitialPassword::GROUPS * InitialPassword::GROUP_LENGTH * log(strlen($alphabet), 2));
    }

    public function testItIsRandomEachTimeAndUsesTheWholeAlphabet(): void
    {
        $seen = [];
        $passwords = [];
        for ($i = 0; $i < 500; $i++) {
            $password = InitialPassword::generate();
            $passwords[$password] = true;
            foreach (str_split(str_replace('-', '', $password)) as $c) {
                $seen[$c] = true;
            }
        }
        self::assertCount(500, $passwords, 'no password repeats');
        self::assertCount(strlen(InitialPassword::ALPHABET), $seen, 'every character of the alphabet appears in 10,000 draws');
    }

    public function testItIsHashedWithArgon2idAndPassesThePasswordRules(): void
    {
        $password = InitialPassword::generate();
        $hash = InitialPassword::hash($password);
        self::assertSame('argon2id', password_get_info($hash)['algoName']);
        self::assertTrue(password_verify($password, $hash));
        $user = new User(1, 'usr_01JDZZZZZZZZZZZZZZZZZZZZZZ', 'pat@example.com', 'Pat Person', User::unusablePasswordHash(), false, 'system', null, 1, '2026-12-03 10:00:00.000', 'op', '2026-12-03 10:00:00.000', null, null);
        self::assertSame(['password' => $password], UserRules::forSetPassword(['password' => $password], $user), 'it would pass as a chosen password too');
    }
}
