<?php

declare(strict_types=1);

namespace Mailkern\Users;

/**
 * The one password rule (work item #707, QA report 3), for a person's password (create, edit, the
 * set-password link, "Choose your password", the profile) and a mailbox's password alike: at least 12
 * characters, and not something a guesser tries first. Refused: one character or a short pattern repeated
 * (aaaaaaaaaaaa, abcabcabcabc), a plain sequence (abcdefghijkl, 123456789012, qwertyuiopas, also backwards),
 * and any of the known words of its context, also typed more than once: the e-mail or mailbox address, its
 * part before the @, the person's name, the tenant's name. Case, spaces and punctuation do not matter for
 * that comparison.
 *
 * The admin UI shows a hint while typing (resources/js/app.js); that hint is advice, this rule decides.
 */
final class PasswordRule
{
    public const int MIN = 12;

    /** Rows a person runs a finger along, and the digits; each also backwards. */
    private const array SEQUENCES = [
        'abcdefghijklmnopqrstuvwxyz',
        '1234567890',
        'qwertyuiop', 'asdfghjkl', 'zxcvbnm',
        'qwertzuiop', 'yxcvbnm',
        'azertyuiop', 'qsdfghjklm', 'wxcvbn',
        'qwertyuiopasdfghjklzxcvbnm',
        'qwertzuiopasdfghjklyxcvbnm',
    ];

    /**
     * Why the password is refused, in one plain sentence, or null when it passes. The length is checked by
     * the caller's field rules first; this adds the rest.
     *
     * @param array{address?: string, name?: string, tenant?: string} $context
     */
    public static function problem(string $password, array $context = []): ?string
    {
        $plain = self::fold($password);
        if (self::repeatedPattern($password)) {
            return 'The password cannot be one character or a short pattern repeated.';
        }
        if ($plain !== '' && self::sequence($plain)) {
            return 'The password cannot be a plain sequence such as abcdef, 123456 or qwerty.';
        }
        $address = mb_strtolower(trim($context['address'] ?? ''));
        if ($address !== '') {
            $local = explode('@', $address, 2)[0];
            if (self::isWord($plain, $address) || self::isWord($plain, $local)) {
                return 'The password cannot be the e-mail address or its part before the @.';
            }
        }
        if (self::isWord($plain, $context['name'] ?? '')) {
            return 'The password cannot be the name, not even typed more than once.';
        }
        if (self::isWord($plain, $context['tenant'] ?? '')) {
            return 'The password cannot be the tenant\'s name.';
        }
        return null;
    }

    /** Lowercase letters and digits only: "Pat Person!" and "pat.person" are the same word. */
    private static function fold(string $text): string
    {
        return (string) preg_replace('/[^\p{L}\p{N}]+/u', '', mb_strtolower($text));
    }

    /** The whole password is $word, once or several times over. */
    private static function isWord(string $plain, string $word): bool
    {
        $word = self::fold($word);
        if ($word === '' || $plain === '' || strlen($plain) % strlen($word) !== 0) {
            return false;
        }
        return str_repeat($word, intdiv(strlen($plain), strlen($word))) === $plain;
    }

    /** One to three characters, repeated to the end: aaaa…, abab…, abcabc…. */
    private static function repeatedPattern(string $password): bool
    {
        $chars = mb_str_split(mb_strtolower($password));
        $n = count($chars);
        for ($unit = 1; $unit <= 3 && $unit < $n; $unit++) {
            $same = true;
            for ($i = $unit; $i < $n; $i++) {
                if ($chars[$i] !== $chars[$i - $unit]) {
                    $same = false;
                    break;
                }
            }
            if ($same) {
                return true;
            }
        }
        return false;
    }

    /** The password runs along the alphabet, the digits or a keyboard row (wrapping round), either way. */
    private static function sequence(string $plain): bool
    {
        foreach (self::SEQUENCES as $row) {
            $loop = str_repeat($row, intdiv(strlen($plain), strlen($row)) + 2);
            if (str_contains($loop, $plain) || str_contains(strrev($loop), $plain)) {
                return true;
            }
        }
        return false;
    }
}
