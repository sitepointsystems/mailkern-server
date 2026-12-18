<?php

declare(strict_types=1);

namespace Mailkern\Auth;

/**
 * The initial password of an account created by "Add member" (docs/PLAN.md, R2a and decision 13).
 *
 * - 20 characters from PHP's CSPRNG (random_int), in five groups of four joined by "-", so it can be read
 *   out or typed: about 117 bits.
 * - The alphabet leaves out characters that look alike in common fonts: 0 and O, 1, I and l.
 * - It is hashed with Argon2id like every password. The value leaves Mailkern only in the one answer
 *   that issued it; it is never logged, audited or stored in clear.
 * - It opens only the "Choose your password" page: the account carries must_change_password until the
 *   person chooses their own.
 */
final class InitialPassword
{
    public const string ALPHABET = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789';
    public const int GROUPS = 5;
    public const int GROUP_LENGTH = 4;
    public const string PATTERN = '/^[A-HJ-NP-Za-km-z2-9]{4}(-[A-HJ-NP-Za-km-z2-9]{4}){4}$/';

    public static function generate(): string
    {
        $last = strlen(self::ALPHABET) - 1;
        $groups = [];
        for ($g = 0; $g < self::GROUPS; $g++) {
            $group = '';
            for ($i = 0; $i < self::GROUP_LENGTH; $i++) {
                $group .= self::ALPHABET[random_int(0, $last)];
            }
            $groups[] = $group;
        }
        return implode('-', $groups);
    }

    public static function hash(string $password): string
    {
        return password_hash($password, PASSWORD_ARGON2ID);
    }
}
