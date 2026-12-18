<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Shared\QrCode;
use Mailkern\Tests\Support\QrReader;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

/**
 * The QR code of the set-up page (work item #728) against the standard's own vectors (Reed-Solomon, the format and
 * version information) and read back by a reader written here from ISO/IEC 18004, apart from the encoder: it finds
 * the format in both of its copies, unmasks, walks the zigzag, takes the blocks apart, checks that every block's
 * Reed-Solomon syndromes are zero and decodes the byte-mode text. That a phone's camera reads it is on the owner's
 * device test sheet.
 */
final class QrCodeTest extends TestCase
{
    public function testReedSolomonMatchesTheWorkedExample(): void
    {
        // "HELLO WORLD" as 1-M: the 16 data codewords and their 10 correction codewords (the standard's annex example).
        $data = [32, 91, 11, 120, 209, 114, 220, 77, 67, 64, 236, 17, 236, 17, 236, 17];
        self::assertSame([196, 35, 39, 119, 235, 215, 231, 226, 93, 23], QrCode::reedSolomon($data, 10));
    }

    public function testFormatAndVersionBitsAreTheStandardsTables(): void
    {
        // Level M, masks 0 to 7 (ISO/IEC 18004 table C.1).
        $m = ['101010000010010', '101000100100101', '101111001111100', '101101101001011', '100010111111001', '100000011001110', '100111110010111', '100101010100000'];
        foreach ($m as $mask => $bits) {
            self::assertSame($bits, sprintf('%015b', QrCode::formatBits($mask)), "mask $mask");
        }
        // Versions 7 and 20 (table D.1).
        self::assertSame('000111110010010100', sprintf('%018b', QrCode::versionBits(7)));
        self::assertSame('010100100110100110', sprintf('%018b', QrCode::versionBits(20)));
    }

    public function testTheVersionGrowsWithTheText(): void
    {
        self::assertSame(1, QrCode::encode(str_repeat('a', 14))->version);
        self::assertSame(2, QrCode::encode(str_repeat('a', 15))->version);
        self::assertSame(14, QrCode::capacity(1));
        self::assertSame(84, QrCode::capacity(5));
        self::assertSame(666, QrCode::capacity(20));
        self::assertSame(5, QrCode::encode(str_repeat('a', 84))->version);
        self::assertSame(6, QrCode::encode(str_repeat('a', 85))->version);
        $this->expectException(\InvalidArgumentException::class);
        QrCode::encode(str_repeat('a', 667));
    }

    /** @return iterable<string, array{string}> */
    public static function texts(): iterable
    {
        yield 'a short URL' => ['https://example.com/'];
        yield 'a set-up link' => ['https://app.mailkern.example/setup/profile/' . str_repeat('Ab3_-', 8) . 'xyz'];
        yield 'version 7 and up carries its version' => [str_repeat('0123456789', 15)];
        yield 'two block groups, 16-bit count' => [str_repeat('mailkern-', 40)];
        yield 'bytes beyond ASCII' => ["Grüße, \xe2\x9c\x93 example.com"];
        yield 'the most' => [str_repeat('z', 666)];
    }

    #[DataProvider('texts')]
    public function testTheCodeReadsBack(string $text): void
    {
        $qr = QrCode::encode($text);
        self::assertSame(17 + 4 * $qr->version, $qr->size());
        self::assertSame($text, QrReader::read($qr));
    }

    public function testTheSvgDrawsEveryDarkModule(): void
    {
        $qr = QrCode::encode('https://example.com/');
        $svg = $qr->svg(200, 'Scan to set up <you>');
        $doc = new \DOMDocument();
        self::assertTrue($doc->loadXML($svg, LIBXML_NONET));
        $n = $qr->size() + 2 * QrCode::QUIET_ZONE;
        self::assertSame("0 0 $n $n", $doc->documentElement?->getAttribute('viewBox'));
        self::assertSame('Scan to set up <you>', $doc->documentElement?->getAttribute('aria-label'));
        $dark = 0;
        for ($y = 0; $y < $qr->size(); $y++) {
            for ($x = 0; $x < $qr->size(); $x++) {
                $dark += $qr->dark($y, $x) ? 1 : 0;
            }
        }
        self::assertSame($dark, substr_count($svg, 'h1v1h-1z'));
    }
}
