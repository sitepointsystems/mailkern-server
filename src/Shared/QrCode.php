<?php

declare(strict_types=1);

namespace Mailkern\Shared;

/**
 * A QR code (ISO/IEC 18004) for a short text such as a URL, drawn as SVG (work item #728: the set-up page's link to
 * the Apple profile, for the phone's camera). Byte mode, error correction level M (about 15 % may be damaged),
 * versions 1 to 20 (up to 666 bytes), the mask with the lowest penalty of the eight. No library: the steps are the
 * standard's, in order.
 *
 * 1. Data: mode 0100, the byte count (8 bits up to version 9, 16 from 10), the bytes, a terminator, padding to a
 *    byte, then the pad bytes 0xEC and 0x11 to the version's data capacity.
 * 2. Error correction: the data split into the version's blocks, Reed-Solomon over GF(256) (polynomial 0x11D) for
 *    each, data and correction codewords interleaved block by block.
 * 3. The matrix: finder, separator, timing and alignment patterns, the dark module, the version information from
 *    version 7, the codewords in the zigzag from the bottom right, each mask tried with the format information it
 *    implies.
 */
final class QrCode
{
    /** Per version, level M: [EC codewords per block, blocks in group 1, data codewords each, blocks in group 2, data codewords each]. */
    private const array BLOCKS = [
        1 => [10, 1, 16, 0, 0], 2 => [16, 1, 28, 0, 0], 3 => [26, 1, 44, 0, 0], 4 => [18, 2, 32, 0, 0], 5 => [24, 2, 43, 0, 0],
        6 => [16, 4, 27, 0, 0], 7 => [18, 4, 31, 0, 0], 8 => [22, 2, 38, 2, 39], 9 => [22, 3, 36, 2, 37], 10 => [26, 4, 43, 1, 44],
        11 => [30, 1, 50, 4, 51], 12 => [22, 6, 36, 2, 37], 13 => [22, 8, 37, 1, 38], 14 => [24, 4, 40, 5, 41], 15 => [24, 5, 41, 5, 42],
        16 => [28, 7, 45, 3, 46], 17 => [28, 10, 46, 1, 47], 18 => [26, 9, 43, 4, 44], 19 => [26, 3, 44, 11, 45], 20 => [26, 3, 41, 13, 42],
    ];
    /** The alignment pattern centres per version (rows and columns alike). */
    private const array ALIGNMENT = [
        1 => [], 2 => [6, 18], 3 => [6, 22], 4 => [6, 26], 5 => [6, 30], 6 => [6, 34], 7 => [6, 22, 38], 8 => [6, 24, 42], 9 => [6, 26, 46],
        10 => [6, 28, 50], 11 => [6, 30, 54], 12 => [6, 32, 58], 13 => [6, 34, 62], 14 => [6, 26, 46, 66], 15 => [6, 26, 48, 70],
        16 => [6, 26, 50, 74], 17 => [6, 30, 54, 78], 18 => [6, 30, 56, 82], 19 => [6, 30, 58, 86], 20 => [6, 34, 62, 90],
    ];
    /** Level M's two format bits. */
    private const int LEVEL_M = 0b00;
    public const int QUIET_ZONE = 4;

    /** @var list<list<bool>> [row][column], true is dark */
    private array $modules = [];
    /** @var list<list<bool>> */
    private array $function = [];
    private int $size;
    public readonly int $mask;

    private function __construct(public readonly int $version, string $text)
    {
        $this->size = 17 + 4 * $version;
        $codewords = self::interleave($version, self::dataCodewords($version, $text));
        $this->drawFunctionPatterns();
        $this->drawCodewords($codewords);
        $best = null;
        $bestPenalty = PHP_INT_MAX;
        for ($mask = 0; $mask < 8; $mask++) {
            $this->applyMask($mask);
            $this->drawFormat($mask);
            $penalty = $this->penalty();
            if ($penalty < $bestPenalty) {
                [$best, $bestPenalty] = [$mask, $penalty];
            }
            $this->applyMask($mask); // XOR again: undone
        }
        $this->mask = (int) $best;
        $this->applyMask($this->mask);
        $this->drawFormat($this->mask);
    }

    /** The smallest version that holds the text. */
    public static function encode(string $text): self
    {
        foreach (array_keys(self::BLOCKS) as $version) {
            if (strlen($text) <= self::capacity($version)) {
                return new self($version, $text);
            }
        }
        throw new \InvalidArgumentException('The text is too long for a QR code here (at most ' . self::capacity(20) . ' bytes).');
    }

    /** The bytes a version holds in byte mode at level M. */
    public static function capacity(int $version): int
    {
        [, $b1, $d1, $b2, $d2] = self::BLOCKS[$version];
        $bits = ($b1 * $d1 + $b2 * $d2) * 8 - 4 - ($version < 10 ? 8 : 16);
        return intdiv($bits, 8);
    }

    public function size(): int
    {
        return $this->size;
    }

    public function dark(int $row, int $column): bool
    {
        return $this->modules[$row][$column];
    }

    /** The side of the drawing in modules, with the quiet zone on every side. */
    public function viewSize(): int
    {
        return $this->size + 2 * self::QUIET_ZONE;
    }

    /** The dark modules as SVG path data, one unit square each, offset by the quiet zone (digits and M, h, v, z only). */
    public function path(): string
    {
        $d = '';
        for ($y = 0; $y < $this->size; $y++) {
            for ($x = 0; $x < $this->size; $x++) {
                if ($this->modules[$y][$x]) {
                    $d .= 'M' . ($x + self::QUIET_ZONE) . ' ' . ($y + self::QUIET_ZONE) . 'h1v1h-1z';
                }
            }
        }
        return $d;
    }

    /** The code as a standalone SVG document; $pixels is its drawn width. */
    public function svg(int $pixels = 220, string $label = 'QR code'): string
    {
        $n = $this->viewSize();
        $l = htmlspecialchars($label, ENT_XML1 | ENT_QUOTES, 'UTF-8');
        return '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ' . $n . ' ' . $n . '" width="' . $pixels . '" height="' . $pixels . '" role="img" aria-label="' . $l . '" shape-rendering="crispEdges">'
            . '<rect width="' . $n . '" height="' . $n . '" fill="#fff"/><path fill="#000" d="' . $this->path() . '"/></svg>';
    }

    /**
     * Step 1: the data codewords of a version, padded to its capacity.
     *
     * @return list<int>
     */
    public static function dataCodewords(int $version, string $text): array
    {
        [, $b1, $d1, $b2, $d2] = self::BLOCKS[$version];
        $capacity = ($b1 * $d1 + $b2 * $d2) * 8;
        $bits = [];
        $put = static function (int $value, int $count) use (&$bits): void {
            for ($i = $count - 1; $i >= 0; $i--) {
                $bits[] = ($value >> $i) & 1;
            }
        };
        $put(0b0100, 4);
        $put(strlen($text), $version < 10 ? 8 : 16);
        foreach (str_split($text) as $byte) {
            $put(ord($byte), 8);
        }
        if (count($bits) > $capacity) {
            throw new \InvalidArgumentException('The text does not fit this version.');
        }
        $put(0, min(4, $capacity - count($bits)));
        $put(0, (8 - count($bits) % 8) % 8);
        $out = [];
        foreach (array_chunk($bits, 8) as $chunk) {
            $out[] = (int) bindec(implode('', $chunk));
        }
        for ($pad = 0xEC; count($out) < $capacity / 8; $pad ^= 0xEC ^ 0x11) {
            $out[] = $pad;
        }
        return $out;
    }

    /**
     * Step 2: the blocks with their correction codewords, interleaved.
     *
     * @param list<int> $data
     * @return list<int>
     */
    public static function interleave(int $version, array $data): array
    {
        [$ec, $b1, $d1, $b2, $d2] = self::BLOCKS[$version];
        $blocks = [];
        $at = 0;
        foreach ([[$b1, $d1], [$b2, $d2]] as [$count, $length]) {
            for ($i = 0; $i < $count; $i++) {
                $chunk = array_slice($data, $at, $length);
                $at += $length;
                $blocks[] = [$chunk, self::reedSolomon($chunk, $ec)];
            }
        }
        $out = [];
        for ($i = 0; $i < max($d1, $d2); $i++) {
            foreach ($blocks as [$chunk]) {
                if ($i < count($chunk)) {
                    $out[] = $chunk[$i];
                }
            }
        }
        for ($i = 0; $i < $ec; $i++) {
            foreach ($blocks as [, $correction]) {
                $out[] = $correction[$i];
            }
        }
        return $out;
    }

    /**
     * The Reed-Solomon correction codewords of a block: the remainder of data·x^n divided by the generator
     * (x - α^0)…(x - α^(n-1)) over GF(256) with the polynomial x^8 + x^4 + x^3 + x^2 + 1.
     *
     * @param list<int> $data
     * @return list<int>
     */
    public static function reedSolomon(array $data, int $n): array
    {
        [$exp, $log] = self::galois();
        $generator = [1];
        for ($i = 0; $i < $n; $i++) {
            $next = array_fill(0, count($generator) + 1, 0);
            foreach ($generator as $j => $g) {
                $next[$j] ^= $g;
                $next[$j + 1] ^= $g === 0 ? 0 : $exp[($log[$g] + $i) % 255];
            }
            $generator = $next;
        }
        $remainder = array_fill(0, $n, 0);
        foreach ($data as $byte) {
            $factor = $byte ^ array_shift($remainder);
            $remainder[] = 0;
            if ($factor !== 0) {
                for ($j = 0; $j < $n; $j++) {
                    $g = $generator[$j + 1];
                    $remainder[$j] ^= $g === 0 ? 0 : $exp[($log[$g] + $log[$factor]) % 255];
                }
            }
        }
        return $remainder;
    }

    /** @return array{0: list<int>, 1: array<int, int>} the powers of α and their logarithms */
    private static function galois(): array
    {
        static $tables = null;
        if ($tables === null) {
            $exp = [];
            $log = [];
            $x = 1;
            for ($i = 0; $i < 255; $i++) {
                $exp[$i] = $x;
                $log[$x] = $i;
                $x <<= 1;
                if ($x & 0x100) {
                    $x ^= 0x11D;
                }
            }
            $tables = [$exp, $log];
        }
        return $tables;
    }

    /** The 15 format bits for level M and a mask: BCH(15,5) with 0x537, XOR 0x5412. */
    public static function formatBits(int $mask): int
    {
        $data = (self::LEVEL_M << 3) | $mask;
        $rem = $data;
        for ($i = 0; $i < 10; $i++) {
            $rem = ($rem << 1) ^ (($rem >> 9) * 0x537);
        }
        return (($data << 10) | ($rem & 0x3FF)) ^ 0x5412;
    }

    /** The 18 version bits from version 7: BCH(18,6) with 0x1F25. */
    public static function versionBits(int $version): int
    {
        $rem = $version;
        for ($i = 0; $i < 12; $i++) {
            $rem = ($rem << 1) ^ (($rem >> 11) * 0x1F25);
        }
        return ($version << 12) | ($rem & 0xFFF);
    }

    private function set(int $x, int $y, bool $dark): void
    {
        $this->modules[$y][$x] = $dark;
        $this->function[$y][$x] = true;
    }

    private function drawFunctionPatterns(): void
    {
        $n = $this->size;
        $this->modules = array_fill(0, $n, array_fill(0, $n, false));
        $this->function = array_fill(0, $n, array_fill(0, $n, false));
        for ($i = 0; $i < $n; $i++) {
            $this->set(6, $i, $i % 2 === 0);
            $this->set($i, 6, $i % 2 === 0);
        }
        foreach ([[3, 3], [$n - 4, 3], [3, $n - 4]] as [$cx, $cy]) {
            for ($dy = -4; $dy <= 4; $dy++) {
                for ($dx = -4; $dx <= 4; $dx++) {
                    $x = $cx + $dx;
                    $y = $cy + $dy;
                    if ($x >= 0 && $x < $n && $y >= 0 && $y < $n) {
                        $dist = max(abs($dx), abs($dy));
                        $this->set($x, $y, $dist !== 2 && $dist !== 4);
                    }
                }
            }
        }
        $centres = self::ALIGNMENT[$this->version];
        $last = count($centres) - 1;
        foreach ($centres as $i => $cy) {
            foreach ($centres as $j => $cx) {
                if (($i === 0 && $j === 0) || ($i === 0 && $j === $last) || ($i === $last && $j === 0)) {
                    continue; // where the finders are
                }
                for ($dy = -2; $dy <= 2; $dy++) {
                    for ($dx = -2; $dx <= 2; $dx++) {
                        $this->set($cx + $dx, $cy + $dy, max(abs($dx), abs($dy)) !== 1);
                    }
                }
            }
        }
        $this->drawFormat(0); // reserves the format areas and sets the dark module
        if ($this->version >= 7) {
            $bits = self::versionBits($this->version);
            for ($i = 0; $i < 18; $i++) {
                $bit = (($bits >> $i) & 1) === 1;
                $a = $n - 11 + $i % 3;
                $b = intdiv($i, 3);
                $this->set($a, $b, $bit);
                $this->set($b, $a, $bit);
            }
        }
    }

    private function drawFormat(int $mask): void
    {
        $bits = self::formatBits($mask);
        $bit = static fn (int $i): bool => (($bits >> $i) & 1) === 1;
        $n = $this->size;
        for ($i = 0; $i <= 5; $i++) {
            $this->set(8, $i, $bit($i));
        }
        $this->set(8, 7, $bit(6));
        $this->set(8, 8, $bit(7));
        $this->set(7, 8, $bit(8));
        for ($i = 9; $i < 15; $i++) {
            $this->set(14 - $i, 8, $bit($i));
        }
        for ($i = 0; $i < 8; $i++) {
            $this->set($n - 1 - $i, 8, $bit($i));
        }
        for ($i = 8; $i < 15; $i++) {
            $this->set(8, $n - 15 + $i, $bit($i));
        }
        $this->set(8, $n - 8, true); // the dark module
    }

    /** @param list<int> $codewords */
    private function drawCodewords(array $codewords): void
    {
        $n = $this->size;
        $total = count($codewords) * 8;
        $i = 0;
        for ($right = $n - 1; $right >= 1; $right -= 2) {
            if ($right === 6) {
                $right = 5; // the vertical timing pattern's column is skipped
            }
            for ($vert = 0; $vert < $n; $vert++) {
                for ($j = 0; $j < 2; $j++) {
                    $x = $right - $j;
                    $upward = (($right + 1) & 2) === 0;
                    $y = $upward ? $n - 1 - $vert : $vert;
                    if (!$this->function[$y][$x] && $i < $total) {
                        $this->modules[$y][$x] = (($codewords[$i >> 3] >> (7 - ($i & 7))) & 1) === 1;
                        $i++;
                    }
                }
            }
        }
    }

    private function applyMask(int $mask): void
    {
        for ($y = 0; $y < $this->size; $y++) {
            for ($x = 0; $x < $this->size; $x++) {
                if ($this->function[$y][$x]) {
                    continue;
                }
                $flip = match ($mask) {
                    0 => ($x + $y) % 2 === 0,
                    1 => $y % 2 === 0,
                    2 => $x % 3 === 0,
                    3 => ($x + $y) % 3 === 0,
                    4 => (intdiv($x, 3) + intdiv($y, 2)) % 2 === 0,
                    5 => ($x * $y) % 2 + ($x * $y) % 3 === 0,
                    6 => (($x * $y) % 2 + ($x * $y) % 3) % 2 === 0,
                    default => ((($x + $y) % 2) + ($x * $y) % 3) % 2 === 0,
                };
                if ($flip) {
                    $this->modules[$y][$x] = !$this->modules[$y][$x];
                }
            }
        }
    }

    /** The standard's penalty (rules N1 to N4): runs, 2×2 blocks, finder-like patterns, the share of dark modules. */
    private function penalty(): int
    {
        $n = $this->size;
        $score = 0;
        $lines = [];
        for ($i = 0; $i < $n; $i++) {
            $row = '';
            $column = '';
            for ($j = 0; $j < $n; $j++) {
                $row .= $this->modules[$i][$j] ? '1' : '0';
                $column .= $this->modules[$j][$i] ? '1' : '0';
            }
            $lines[] = $row;
            $lines[] = $column;
        }
        foreach ($lines as $line) {
            preg_match_all('/0{5,}|1{5,}/', $line, $runs);
            foreach ($runs[0] as $run) {
                $score += 3 + strlen($run) - 5;
            }
            $score += 40 * (preg_match_all('/(?=10111010000|00001011101)/', $line));
        }
        for ($y = 0; $y < $n - 1; $y++) {
            for ($x = 0; $x < $n - 1; $x++) {
                $c = $this->modules[$y][$x];
                if ($c === $this->modules[$y][$x + 1] && $c === $this->modules[$y + 1][$x] && $c === $this->modules[$y + 1][$x + 1]) {
                    $score += 3;
                }
            }
        }
        $dark = 0;
        foreach ($this->modules as $row) {
            $dark += count(array_filter($row));
        }
        $score += 10 * intdiv(abs(intdiv($dark * 100, $n * $n) - 50), 5);
        return $score;
    }
}
