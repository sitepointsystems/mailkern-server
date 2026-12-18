<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Support;

/** Pictures made in the test with GD, for the profile picture's tests (work item #737). */
trait PictureFixtures
{
    /** An image of $width by $height: the left half red, the right half blue. */
    protected static function picture(string $type, int $width = 300, int $height = 200): string
    {
        $image = imagecreatetruecolor($width, $height);
        imagefilledrectangle($image, 0, 0, intdiv($width, 2) - 1, $height - 1, (int) imagecolorallocate($image, 220, 0, 0));
        imagefilledrectangle($image, intdiv($width, 2), 0, $width - 1, $height - 1, (int) imagecolorallocate($image, 0, 0, 220));
        ob_start();
        match ($type) {
            'png' => imagepng($image),
            'jpeg' => imagejpeg($image, null, 90),
            'webp' => imagewebp($image, null, 90),
            'gif' => imagegif($image),
        };
        return (string) ob_get_clean();
    }

    /**
     * A JPEG with an EXIF block (orientation $orientation and a GPS-like text) and a comment that looks like code,
     * both right after the start marker: what a hostile or careless upload carries.
     */
    protected static function jpegWithMetadata(int $orientation, string $secret, int $width = 200, int $height = 100): string
    {
        $jpeg = self::picture('jpeg', $width, $height);
        $tiff = "MM\x00\x2A\x00\x00\x00\x08" . "\x00\x01" . "\x01\x12\x00\x03\x00\x00\x00\x01" . pack('n', $orientation) . "\x00\x00" . "\x00\x00\x00\x00" . $secret;
        $app1 = "\xFF\xE1" . pack('n', 2 + 6 + strlen($tiff)) . "Exif\x00\x00" . $tiff;
        $comment = '<?php echo "' . $secret . '"; ?>';
        $com = "\xFF\xFE" . pack('n', 2 + strlen($comment)) . $comment;
        return substr($jpeg, 0, 2) . $app1 . $com . substr($jpeg, 2);
    }

    /** The colour at x, y of a stored picture, as [red, green, blue]. */
    protected static function colourAt(string $webp, int $x, int $y): array
    {
        $image = imagecreatefromstring($webp);
        self::assertInstanceOf(\GdImage::class, $image);
        $c = imagecolorat($image, $x, $y);
        return [($c >> 16) & 0xFF, ($c >> 8) & 0xFF, $c & 0xFF];
    }
}
