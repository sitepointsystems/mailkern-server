<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Users;

use Mailkern\Kernel\Failure;

/**
 * A profile picture as Mailkern stores it (work item #737): whatever was uploaded is only read, never kept. The
 * type comes from the first bytes, not from a name or a header; PNG, JPEG and WebP up to 2 MB are taken. GD decodes
 * the image, its centre square is scaled to 256 by 256 and encoded anew as WebP. The new file holds pixels only: no
 * EXIF, no colour profile, no comments, no trailing data, so nothing hostile in the upload survives. A JPEG's EXIF
 * orientation is applied to the pixels first, so a phone photo stands the right way up without its metadata.
 */
final class PictureImage
{
    public const int MAX_BYTES = 2 * 1024 * 1024;
    public const int SIZE = 256;
    public const string CONTENT_TYPE = 'image/webp';
    /** Larger images are refused before they are decoded: a small file can claim a huge canvas. */
    private const int MAX_SIDE = 8000;
    private const int MAX_PIXELS = 40_000_000;

    /** 'png', 'jpeg' or 'webp' from the file's first bytes; null for anything else. */
    public static function detect(string $bytes): ?string
    {
        return match (true) {
            str_starts_with($bytes, "\x89PNG\r\n\x1a\n") => 'png',
            str_starts_with($bytes, "\xFF\xD8\xFF") => 'jpeg',
            strlen($bytes) >= 12 && str_starts_with($bytes, 'RIFF') && substr($bytes, 8, 4) === 'WEBP' => 'webp',
            default => null,
        };
    }

    /**
     * The stored form of an upload: 256 by 256 WebP. A refusal is a 422 on $pointer with a code the UI shows:
     * picture_empty, picture_too_large, picture_type, picture_dimensions or picture_undecodable.
     */
    public static function normalise(string $bytes, string $pointer = '/image'): string
    {
        if ($bytes === '') {
            throw Failure::field($pointer, 'picture_empty', 'Choose a picture to upload.');
        }
        if (strlen($bytes) > self::MAX_BYTES) {
            throw Failure::field($pointer, 'picture_too_large', 'The picture is larger than 2 MB. Choose a smaller one.');
        }
        $type = self::detect($bytes);
        if ($type === null) {
            throw Failure::field($pointer, 'picture_type', 'Only PNG, JPEG and WebP pictures can be used.');
        }
        // The first chunk must be the one the format starts with (PNG's IHDR, a WebP's VP8 header), so a signature
        // in front of anything else is not read for its size.
        $first = substr($bytes, 12, 4);
        $info = match (true) {
            $type === 'png' && $first !== 'IHDR', $type === 'webp' && !in_array($first, ['VP8 ', 'VP8L', 'VP8X'], true) => false,
            default => self::quietly(static fn () => getimagesizefromstring($bytes)),
        };
        if (!is_array($info) || ($info[2] ?? null) !== self::imageType($type) || (int) $info[0] < 1 || (int) $info[1] < 1) {
            throw Failure::field($pointer, 'picture_undecodable', 'This file could not be read as a picture.');
        }
        [$width, $height] = [(int) $info[0], (int) $info[1]];
        if ($width > self::MAX_SIDE || $height > self::MAX_SIDE || $width * $height > self::MAX_PIXELS) {
            throw Failure::field($pointer, 'picture_dimensions', 'The picture is too large to process: at most 8000 pixels on a side.');
        }
        $source = self::quietly(static fn () => imagecreatefromstring($bytes));
        if (!$source instanceof \GdImage) {
            throw Failure::field($pointer, 'picture_undecodable', 'This file could not be read as a picture.');
        }
        if ($type === 'jpeg') {
            $source = self::upright($source, self::jpegOrientation($bytes));
        }
        $w = imagesx($source);
        $h = imagesy($source);
        $side = min($w, $h);
        $out = imagecreatetruecolor(self::SIZE, self::SIZE);
        imagealphablending($out, false);
        imagesavealpha($out, true);
        imagefill($out, 0, 0, (int) imagecolorallocatealpha($out, 0, 0, 0, 127));
        imagecopyresampled($out, $source, 0, 0, intdiv($w - $side, 2), intdiv($h - $side, 2), self::SIZE, self::SIZE, $side, $side);
        ob_start();
        $written = imagewebp($out, null, 85);
        $encoded = (string) ob_get_clean();
        if (!$written || $encoded === '') {
            throw new \RuntimeException('GD could not encode the profile picture as WebP.');
        }
        return $encoded;
    }

    private static function imageType(string $type): int
    {
        return match ($type) {
            'png' => IMAGETYPE_PNG,
            'jpeg' => IMAGETYPE_JPEG,
            default => IMAGETYPE_WEBP,
        };
    }

    /**
     * GD reports a broken file with a warning before it returns false; that warning is the refusal, not an error.
     *
     * @template T
     * @param callable(): T $fn
     * @return T|false
     */
    private static function quietly(callable $fn): mixed
    {
        set_error_handler(static fn (): bool => true);
        try {
            return $fn();
        } catch (\ValueError) {
            return false;
        } finally {
            restore_error_handler();
        }
    }

    /** Turns the pixels the way EXIF orientation 1 to 8 says, so the stored picture needs no orientation tag. */
    private static function upright(\GdImage $image, int $orientation): \GdImage
    {
        if (in_array($orientation, [2, 4, 5, 7], true)) {
            imageflip($image, IMG_FLIP_HORIZONTAL);
        }
        $angle = match ($orientation) {
            // imagerotate turns counter-clockwise: 6 needs a quarter turn clockwise, 5 and 7 are 8 and 6 mirrored.
            3, 4 => 180,
            6, 7 => 270,
            5, 8 => 90,
            default => 0,
        };
        if ($angle === 0) {
            return $image;
        }
        $rotated = imagerotate($image, $angle, 0);
        return $rotated instanceof \GdImage ? $rotated : $image;
    }

    /**
     * The orientation tag (0x0112) of a JPEG's EXIF block, read by hand so no exif extension is needed; 1 (as
     * stored) when there is none or the block is malformed. Only bounded reads inside the file.
     */
    public static function jpegOrientation(string $jpeg): int
    {
        $length = strlen($jpeg);
        $pos = 2;
        while ($pos + 4 <= $length && $jpeg[$pos] === "\xFF") {
            $marker = ord($jpeg[$pos + 1]);
            if ($marker === 0xDA || $marker === 0xD9) {
                break; // the image data starts: no EXIF came before it
            }
            $size = unpack('n', substr($jpeg, $pos + 2, 2))[1];
            if ($size < 2 || $pos + 2 + $size > $length) {
                break;
            }
            if ($marker === 0xE1 && substr($jpeg, $pos + 4, 6) === "Exif\0\0") {
                return self::tiffOrientation(substr($jpeg, $pos + 10, $size - 8));
            }
            $pos += 2 + $size;
        }
        return 1;
    }

    private static function tiffOrientation(string $tiff): int
    {
        if (strlen($tiff) < 8) {
            return 1;
        }
        $order = substr($tiff, 0, 2);
        if ($order !== 'II' && $order !== 'MM') {
            return 1;
        }
        $short = $order === 'II' ? 'v' : 'n';
        $long = $order === 'II' ? 'V' : 'N';
        $ifd = unpack($long, substr($tiff, 4, 4))[1];
        if ($ifd + 2 > strlen($tiff)) {
            return 1;
        }
        $count = unpack($short, substr($tiff, $ifd, 2))[1];
        for ($i = 0; $i < min($count, 512); $i++) {
            $entry = $ifd + 2 + $i * 12;
            if ($entry + 12 > strlen($tiff)) {
                break;
            }
            if (unpack($short, substr($tiff, $entry, 2))[1] === 0x0112) {
                $value = unpack($short, substr($tiff, $entry + 8, 2))[1];
                return $value >= 1 && $value <= 8 ? $value : 1;
            }
        }
        return 1;
    }
}
