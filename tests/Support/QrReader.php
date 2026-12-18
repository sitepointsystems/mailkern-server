<?php

declare(strict_types=1);

namespace Mailkern\Tests\Support;

use Mailkern\Shared\QrCode;

/**
 * A QR reader for a clean matrix (no image processing), for the tests of the set-up page's QR code (work item #728),
 * written from ISO/IEC 18004 apart from the encoder: it reads both copies of the format information and checks each
 * against its BCH code, the version information from version 7, unmasks, walks the zigzag around the function
 * patterns (the alignment centres computed as annex E describes, not looked up), takes the blocks apart, checks that
 * every block's Reed-Solomon syndromes are zero, and decodes the byte-mode text.
 */
final class QrReader
{
    /** Level M (ISO/IEC 18004 table 9): version => [EC codewords per block, blocks, data codewords, blocks, data codewords]. */
    private const array BLOCKS = [
        1 => [10, 1, 16, 0, 0], 2 => [16, 1, 28, 0, 0], 3 => [26, 1, 44, 0, 0], 4 => [18, 2, 32, 0, 0], 5 => [24, 2, 43, 0, 0],
        6 => [16, 4, 27, 0, 0], 7 => [18, 4, 31, 0, 0], 8 => [22, 2, 38, 2, 39], 9 => [22, 3, 36, 2, 37], 10 => [26, 4, 43, 1, 44],
        11 => [30, 1, 50, 4, 51], 12 => [22, 6, 36, 2, 37], 13 => [22, 8, 37, 1, 38], 14 => [24, 4, 40, 5, 41], 15 => [24, 5, 41, 5, 42],
        16 => [28, 7, 45, 3, 46], 17 => [28, 10, 46, 1, 47], 18 => [26, 9, 43, 4, 44], 19 => [26, 3, 44, 11, 45], 20 => [26, 3, 41, 13, 42],
    ];

    public static function read(QrCode $qr): string
    {
        $n = $qr->size();
        $version = intdiv($n - 17, 4);
        $m = static fn (int $x, int $y): bool => $qr->dark($y, $x);

        // The format information: both copies, equal, and a valid BCH(15,5) codeword under the mask 0x5412.
        $first = 0;
        $positions = [[8, 0], [8, 1], [8, 2], [8, 3], [8, 4], [8, 5], [8, 7], [8, 8], [7, 8], [5, 8], [4, 8], [3, 8], [2, 8], [1, 8], [0, 8]];
        foreach ($positions as $i => [$x, $y]) {
            $first |= ($m($x, $y) ? 1 : 0) << $i;
        }
        $second = 0;
        for ($i = 0; $i < 8; $i++) {
            $second |= ($m($n - 1 - $i, 8) ? 1 : 0) << $i;
        }
        for ($i = 8; $i < 15; $i++) {
            $second |= ($m(8, $n - 15 + $i) ? 1 : 0) << $i;
        }
        if ($first !== $second || !self::bchValid($first ^ 0x5412, 0x537, 10)) {
            throw new \RuntimeException('format information unreadable');
        }
        $format = ($first ^ 0x5412) >> 10;
        if ($format >> 3 !== 0b00) {
            throw new \RuntimeException('not level M');
        }
        $mask = $format & 7;
        if (!$m(8, $n - 8)) {
            throw new \RuntimeException('no dark module');
        }
        if ($version >= 7) {
            $bits = 0;
            for ($i = 0; $i < 18; $i++) {
                $bits |= ($m($n - 11 + $i % 3, intdiv($i, 3)) ? 1 : 0) << $i;
            }
            if ($bits >> 12 !== $version || !self::bchValid($bits, 0x1F25, 12)) {
                throw new \RuntimeException('version information unreadable');
            }
        }

        // The data modules in the zigzag, unmasked.
        $reserved = self::functionModules($n, $version);
        $bitsRead = [];
        for ($right = $n - 1; $right >= 1; $right -= 2) {
            if ($right === 6) {
                $right = 5;
            }
            $upward = (($right + 1) & 2) === 0;
            for ($v = 0; $v < $n; $v++) {
                $y = $upward ? $n - 1 - $v : $v;
                foreach ([$right, $right - 1] as $x) {
                    if (!isset($reserved[$y][$x])) {
                        $dark = ($m($x, $y) xor self::masked($mask, $x, $y));
                        $bitsRead[] = $dark ? 1 : 0;
                    }
                }
            }
        }
        $codewords = [];
        foreach (array_chunk($bitsRead, 8) as $chunk) {
            if (count($chunk) === 8) {
                $codewords[] = (int) bindec(implode('', $chunk));
            }
        }

        // The blocks apart, each checked, the data joined.
        [$ec, $b1, $d1, $b2, $d2] = self::BLOCKS[$version];
        $lengths = array_merge(array_fill(0, $b1, $d1), array_fill(0, $b2, $d2));
        $total = array_sum($lengths) + $ec * count($lengths);
        if (count($codewords) !== $total) {
            throw new \RuntimeException('read ' . count($codewords) . " codewords, the version has $total");
        }
        $blocks = array_fill(0, count($lengths), []);
        $at = 0;
        for ($i = 0; $i < max($d1, $d2); $i++) {
            foreach ($lengths as $b => $len) {
                if ($i < $len) {
                    $blocks[$b][] = $codewords[$at++];
                }
            }
        }
        for ($i = 0; $i < $ec; $i++) {
            foreach (array_keys($lengths) as $b) {
                $blocks[$b][] = $codewords[$at++];
            }
        }
        $data = [];
        foreach ($blocks as $b => $block) {
            if (!self::syndromesZero($block, $ec)) {
                throw new \RuntimeException("block $b fails its Reed-Solomon check");
            }
            array_push($data, ...array_slice($block, 0, $lengths[$b]));
        }

        // Byte mode: 0100, the count, the bytes.
        $bits = implode('', array_map(static fn (int $c): string => sprintf('%08b', $c), $data));
        if (substr($bits, 0, 4) !== '0100') {
            throw new \RuntimeException('not byte mode');
        }
        $countBits = $version < 10 ? 8 : 16;
        $count = (int) bindec(substr($bits, 4, $countBits));
        $text = '';
        for ($i = 0; $i < $count; $i++) {
            $text .= chr((int) bindec(substr($bits, 4 + $countBits + 8 * $i, 8)));
        }
        return $text;
    }

    /** Whether a word is a codeword of the BCH code with this generator (its remainder is zero). */
    private static function bchValid(int $word, int $generator, int $degree): bool
    {
        $top = 0;
        while (($generator >> ($top + 1)) > 0) {
            $top++;
        }
        for ($bit = 31; $bit >= $top; $bit--) {
            if (($word >> $bit) & 1) {
                $word ^= $generator << ($bit - $top);
            }
        }
        return $word === 0 && $top === $degree;
    }

    /** The standard's table 10: i is the row, j the column. */
    private static function masked(int $mask, int $x, int $y): bool
    {
        [$i, $j] = [$y, $x];
        return match ($mask) {
            0 => ($i + $j) % 2 === 0,
            1 => $i % 2 === 0,
            2 => $j % 3 === 0,
            3 => ($i + $j) % 3 === 0,
            4 => (intdiv($i, 2) + intdiv($j, 3)) % 2 === 0,
            5 => (($i * $j) % 2) + (($i * $j) % 3) === 0,
            6 => ((($i * $j) % 2) + (($i * $j) % 3)) % 2 === 0,
            default => ((($i + $j) % 2) + (($i * $j) % 3)) % 2 === 0,
        };
    }

    /** @return array<int, array<int, true>> [row][column] of every module that is not data */
    private static function functionModules(int $n, int $version): array
    {
        $r = [];
        $mark = static function (int $x, int $y) use (&$r, $n): void {
            if ($x >= 0 && $y >= 0 && $x < $n && $y < $n) {
                $r[$y][$x] = true;
            }
        };
        foreach ([[0, 0], [$n - 8, 0], [0, $n - 8]] as [$ox, $oy]) {
            for ($y = 0; $y < 8; $y++) {
                for ($x = 0; $x < 8; $x++) {
                    $mark($ox + $x, $oy + $y); // a finder with its separator
                }
            }
        }
        for ($i = 0; $i < $n; $i++) {
            $mark(6, $i);
            $mark($i, 6);
        }
        for ($i = 0; $i < 9; $i++) {
            $mark(8, $i);
            $mark($i, 8);
        }
        for ($i = 0; $i < 8; $i++) {
            $mark($n - 1 - $i, 8);
            $mark(8, $n - 1 - $i);
        }
        $centres = $version === 1 ? [] : self::alignment($version);
        foreach ($centres as $cy) {
            foreach ($centres as $cx) {
                $nearFinder = ($cx < 9 && $cy < 9) || ($cx > $n - 9 && $cy < 9) || ($cx < 9 && $cy > $n - 9);
                if ($nearFinder) {
                    continue;
                }
                for ($dy = -2; $dy <= 2; $dy++) {
                    for ($dx = -2; $dx <= 2; $dx++) {
                        $mark($cx + $dx, $cy + $dy);
                    }
                }
            }
        }
        if ($version >= 7) {
            for ($i = 0; $i < 6; $i++) {
                for ($j = 0; $j < 3; $j++) {
                    $mark($n - 11 + $j, $i);
                    $mark($i, $n - 11 + $j);
                }
            }
        }
        return $r;
    }

    /** @return list<int> the alignment centres as annex E computes them: from 6 to 4·version+10 in even steps */
    private static function alignment(int $version): array
    {
        $count = intdiv($version, 7) + 2;
        $last = 4 * $version + 10;
        $step = (int) (ceil(($last - 6) / ($count - 1) / 2) * 2);
        $out = [$last];
        for ($i = 1; $i < $count - 1; $i++) {
            array_unshift($out, $last - $i * $step);
        }
        array_unshift($out, 6);
        return $out;
    }

    /** @param list<int> $block */
    private static function syndromesZero(array $block, int $ec): bool
    {
        $exp = [];
        $x = 1;
        for ($i = 0; $i < 255; $i++) {
            $exp[$i] = $x;
            $x <<= 1;
            if ($x & 0x100) {
                $x ^= 0x11D;
            }
        }
        $log = array_flip($exp);
        for ($k = 0; $k < $ec; $k++) {
            $s = 0;
            foreach ($block as $c) {
                $s = ($s === 0 ? 0 : $exp[($log[$s] + $k) % 255]) ^ $c; // Horner: s·α^k + c
            }
            if ($s !== 0) {
                return false;
            }
        }
        return true;
    }
}
