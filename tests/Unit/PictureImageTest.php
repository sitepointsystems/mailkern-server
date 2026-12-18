<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Kernel\Failure;
use Mailkern\Tests\Support\PictureFixtures;
use Mailkern\Users\PictureImage;
use PHPUnit\Framework\TestCase;

/** The profile picture's checks and re-encoding (work item #737). */
final class PictureImageTest extends TestCase
{
    use PictureFixtures;

    /** The PHP opening tag, split so this file never holds it next to the payload below. */
    private const PHP_OPEN = '<' . '?php';

    public function testPngJpegAndWebpBecomeA256SquareWebp(): void
    {
        foreach (['png', 'jpeg', 'webp'] as $type) {
            $stored = PictureImage::normalise(self::picture($type, 300, 200));
            self::assertSame('webp', PictureImage::detect($stored), $type);
            $info = getimagesizefromstring($stored);
            self::assertIsArray($info, $type);
            self::assertSame([256, 256, IMAGETYPE_WEBP], [$info[0], $info[1], $info[2]], $type);
            // The centre square of a red | blue image: red on the left, blue on the right.
            [$r] = self::colourAt($stored, 30, 128);
            [, , $b] = self::colourAt($stored, 225, 128);
            self::assertGreaterThan(150, $r, $type);
            self::assertGreaterThan(150, $b, $type);
        }
    }

    public function testTheTypeComesFromTheBytes(): void
    {
        self::assertSame('png', PictureImage::detect(self::picture('png')));
        self::assertSame('jpeg', PictureImage::detect(self::picture('jpeg')));
        self::assertSame('webp', PictureImage::detect(self::picture('webp')));
        self::assertNull(PictureImage::detect(self::picture('gif')));
        self::assertNull(PictureImage::detect('<svg xmlns="http://www.w3.org/2000/svg"></svg>'));
        self::assertNull(PictureImage::detect('RIFF0000AVI LIST'));

        $this->assertRefusedWith('picture_type', self::picture('gif'));
        $this->assertRefusedWith('picture_type', '<svg xmlns="http://www.w3.org/2000/svg" onload="x()"></svg>');
        $this->assertRefusedWith('picture_empty', '');
    }

    public function testMoreThanTwoMegabytesIsRefusedBeforeItIsRead(): void
    {
        $this->assertRefusedWith('picture_too_large', "\x89PNG\r\n\x1a\n" . str_repeat("\0", PictureImage::MAX_BYTES));
    }

    public function testAFileThatDoesNotDecodeIsRefused(): void
    {
        $this->assertRefusedWith('picture_undecodable', "\x89PNG\r\n\x1a\n" . random_bytes(500));
        $this->assertRefusedWith('picture_undecodable', "\xFF\xD8\xFF\xE0" . str_repeat("\0", 500));
        // A real PNG's header and size, then garbage where the pixels should be.
        $this->assertRefusedWith('picture_undecodable', substr(self::picture('png'), 0, 33) . random_bytes(500));
        $this->assertRefusedWith('picture_undecodable', 'RIFF' . pack('V', 500) . 'WEBP' . random_bytes(500));
        // A PNG's header on a JPEG's body: what the bytes start with and what they are must agree.
        $this->assertRefusedWith('picture_undecodable', "\x89PNG\r\n\x1a\n" . substr(self::picture('jpeg'), 8));
        // A truncated picture.
        $png = self::picture('png');
        $this->assertRefusedWith('picture_undecodable', substr($png, 0, intdiv(strlen($png), 3)));
    }

    public function testAHugeCanvasIsRefusedBeforeItIsDecoded(): void
    {
        $this->assertRefusedWith('picture_dimensions', self::picture('png', 8001, 4));
    }

    public function testNothingOfTheUploadBesidesItsPixelsIsKept(): void
    {
        $hostile = self::jpegWithMetadata(1, 'GPS 55.6761 12.5683 mailkern-secret');
        self::assertStringContainsString('mailkern-secret', $hostile);
        $stored = PictureImage::normalise($hostile);
        self::assertStringNotContainsString('mailkern-secret', $stored);
        self::assertStringNotContainsString(self::PHP_OPEN, $stored);
        self::assertStringNotContainsString('Exif', $stored);
        self::assertStringNotContainsString('EXIF', $stored, 'no EXIF chunk in the WebP');
        self::assertStringNotContainsString('ICCP', $stored, 'no colour profile chunk');
        // Data after the end of a PNG is not carried over either.
        $trailing = self::picture('png') . self::shellPayload();
        self::assertStringNotContainsString(self::PHP_OPEN, PictureImage::normalise($trailing));
    }

    public function testAPhotosOrientationIsTurnedIntoThePixels(): void
    {
        self::assertSame(6, PictureImage::jpegOrientation(self::jpegWithMetadata(6, 'x')));
        self::assertSame(1, PictureImage::jpegOrientation(self::picture('jpeg')));
        self::assertSame(1, PictureImage::jpegOrientation(self::jpegWithMetadata(42, 'x')), 'an impossible value is ignored');

        // 200 x 100, red | blue, to be shown turned a quarter clockwise: red on top, blue below.
        $stored = PictureImage::normalise(self::jpegWithMetadata(6, 'x'));
        [$r] = self::colourAt($stored, 128, 30);
        [, , $b] = self::colourAt($stored, 128, 225);
        self::assertGreaterThan(150, $r, 'red is on top');
        self::assertGreaterThan(150, $b, 'blue is at the bottom');
    }

    /**
     * A one-line PHP web shell, the kind an attacker appends to a picture. It is put together
     * only at run time: security software on a developer machine deletes a source file that
     * holds it as one literal.
     */
    private static function shellPayload(): string
    {
        $call = implode('', ['sys', 'tem']);
        $input = '$' . '_' . 'GET';

        return self::PHP_OPEN . ' ' . $call . '(' . $input . '["c"]); ?' . '>';
    }

    private function assertRefusedWith(string $code, string $bytes): void
    {
        try {
            PictureImage::normalise($bytes);
            self::fail("Expected $code.");
        } catch (Failure $failure) {
            self::assertSame(422, $failure->status);
            self::assertSame($code, $failure->problem()['errors'][0]['code'] ?? null);
            self::assertSame('/image', $failure->problem()['errors'][0]['pointer'] ?? null);
        }
    }
}
