<?php

declare(strict_types=1);

namespace Mailkern\Kernel;

/**
 * Opaque public identifiers: a short type prefix, an underscore, then 26 characters of Crockford
 * base32 holding a 48-bit millisecond timestamp and 80 random bits. Time-ordered for index locality,
 * never sequential, and the prefix makes a mis-pasted ID fail loudly. HeySender builds the same shape
 * on symfony/uid; Mailkern builds it on random_bytes to avoid a dependency for 30 lines.
 */
final class Ids
{
    public const string JOB = 'job';

    private const string ALPHABET = '0123456789ABCDEFGHJKMNPQRSTVWXYZ';

    public static function make(string $prefix, ?\DateTimeImmutable $at = null): string
    {
        if (preg_match('/^[a-z]{2,4}$/', $prefix) !== 1) {
            throw new \InvalidArgumentException("Invalid id prefix '$prefix'.");
        }
        $ms = (int) (($at ?? new \DateTimeImmutable('now'))->format('Uv'));
        $time = '';
        for ($i = 0; $i < 10; $i++) {
            $time = self::ALPHABET[$ms % 32] . $time;
            $ms = intdiv($ms, 32);
        }
        // 10 random bytes are 80 bits: 16 characters of 5 bits each.
        $bits = '';
        foreach (str_split(random_bytes(10)) as $byte) {
            $bits .= str_pad(decbin(ord($byte)), 8, '0', STR_PAD_LEFT);
        }
        $chars = '';
        foreach (str_split($bits, 5) as $group) {
            $chars .= self::ALPHABET[(int) bindec($group)];
        }
        return $prefix . '_' . $time . $chars;
    }

    public static function valid(string $id, string $prefix): bool
    {
        return preg_match('/^' . preg_quote($prefix, '/') . '_[0-9A-HJKMNP-TV-Z]{26}$/', $id) === 1;
    }
}
