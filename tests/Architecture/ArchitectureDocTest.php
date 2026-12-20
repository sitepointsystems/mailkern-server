<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use PHPUnit\Framework\TestCase;

/**
 * The architecture picture (work item #1434, docs/ARCHITECTURE.md) stays true to the code: every folder or file its
 * table names exists; the light and the dark SVG are well-formed and the same picture, only their style blocks
 * differ; the dark one is drawn on neutral black; what is coming is marked as coming in the Mermaid diagram and in
 * the SVG alike; and neither names a product that is not Mailkern's own (website plan, D3).
 */
final class ArchitectureDocTest extends TestCase
{
    private const string ROOT = __DIR__ . '/../..';
    private const string DOC = self::ROOT . '/docs/ARCHITECTURE.md';
    private const string LIGHT = self::ROOT . '/docs/architecture.svg';
    private const string DARK = self::ROOT . '/docs/architecture-dark.svg';

    /** The boxes that are planned, not built: each is marked coming in both pictures. */
    private const array COMING = ['Desktop and phone apps'];

    /** Words that stay out of the public picture; the device-sync words are kept out of every file by NoDeviceSyncInTheCoreTest. */
    private const array NOT_NAMED = ['Exchange'];

    public function testEveryPathInTheTableExists(): void
    {
        $doc = (string) file_get_contents(self::DOC);
        self::assertSame(1, preg_match('/## Where each part lives\n(.*?)\n## /s', $doc, $section), 'The table "Where each part lives" is there.');
        $paths = [];
        foreach (explode("\n", $section[1]) as $line) {
            $cells = explode('|', $line);
            if (count($cells) < 4 || !str_contains($cells[2], '`')) {
                continue;
            }
            preg_match_all('/`([^`]+)`/', $cells[2], $m);
            array_push($paths, ...$m[1]);
        }
        self::assertGreaterThanOrEqual(25, count($paths), 'The table names the parts.');
        $missing = array_values(array_filter($paths, static fn (string $p): bool => !file_exists(self::ROOT . '/' . $p)));
        self::assertSame([], $missing, 'docs/ARCHITECTURE.md names a folder or file that does not exist: update the table.');
    }

    public function testTheImagesTheDocLinksExist(): void
    {
        $doc = (string) file_get_contents(self::DOC);
        foreach (['architecture.svg', 'architecture-dark.svg', 'architecture.png', 'architecture-dark.png'] as $file) {
            self::assertStringContainsString("($file)", $doc);
            self::assertFileExists(self::ROOT . '/docs/' . $file);
        }
        foreach (['architecture.png', 'architecture-dark.png'] as $png) {
            $size = getimagesize(self::ROOT . '/docs/' . $png);
            self::assertNotFalse($size);
            self::assertSame([2560, 1800, IMAGETYPE_PNG], [$size[0], $size[1], $size[2]], "$png is the SVG at twice its size");
        }
    }

    public function testTheTwoSvgsAreWellFormedAndTheSamePicture(): void
    {
        foreach ([self::LIGHT, self::DARK] as $file) {
            $dom = new \DOMDocument();
            self::assertTrue(@$dom->load($file), basename($file) . ' is well-formed XML');
            self::assertSame('svg', $dom->documentElement?->localName);
            self::assertSame('http://www.w3.org/2000/svg', $dom->documentElement->namespaceURI);
        }
        $withoutStyle = static fn (string $file): string => (string) preg_replace('~<style>.*?</style>~s', '', (string) file_get_contents($file));
        self::assertSame($withoutStyle(self::LIGHT), $withoutStyle(self::DARK), 'The dark SVG is the light one with another style block.');
    }

    public function testTheDarkPictureIsOnNeutralBlackWithLightText(): void
    {
        $style = $this->style(self::DARK);
        self::assertSame('#000000', $style['.bg']['fill']);
        foreach (['.group', '.box', '.data', '.strip'] as $class) {
            foreach (['fill', 'stroke'] as $prop) {
                self::assertTrue(self::isGrey($style[$class][$prop]), "$class $prop is neutral grey (no blue cast): {$style[$class][$prop]}");
            }
        }
        foreach (['.h1', '.t', '.s', '.label', '.c'] as $class) {
            $fg = $style[$class]['fill'];
            self::assertTrue(self::isGrey($fg), "$class is neutral: $fg");
            self::assertGreaterThanOrEqual(4.5, self::contrast($fg, $style['.box']['fill']), "$class on a box");
        }
        self::assertGreaterThanOrEqual(4.5, self::contrast($style['.h2']['fill'], $style['.bg']['fill']), 'the accent headings on black');
    }

    public function testComingIsMarkedInBothPictures(): void
    {
        $doc = (string) file_get_contents(self::DOC);
        self::assertSame(1, preg_match('/```mermaid\n(.*?)```/s', $doc, $mermaid));
        $svg = (string) file_get_contents(self::LIGHT);
        foreach (self::COMING as $label) {
            self::assertSame(1, preg_match('/\["' . preg_quote($label, '/') . '[^"]*\(coming\)"\]:::coming/', $mermaid[1]), "Mermaid: $label is marked coming");
            self::assertSame(1, preg_match('~<g id="[a-z-]+" data-coming="true">\s*<rect class="coming"[^>]*/>\s*<text[^>]*>' . preg_quote($label, '~') . '</text>\s*<text[^>]*>\(coming\)</text>~', $svg), "SVG: $label is a dashed box marked coming");
        }
        self::assertSame(count(self::COMING), substr_count($mermaid[1], ':::coming'), 'Mermaid marks nothing else coming');
        self::assertSame(count(self::COMING), substr_count($svg, 'data-coming="true"'), 'The SVG marks nothing else coming');
    }

    public function testThePicturesNameNoOtherProduct(): void
    {
        foreach ([self::DOC, self::LIGHT, self::DARK] as $file) {
            $text = (string) file_get_contents($file);
            foreach (self::NOT_NAMED as $word) {
                self::assertStringNotContainsString($word, $text, basename($file) . " does not name $word");
            }
        }
    }

    /** @return array<string, array<string, string>> class selector => property => value */
    private function style(string $file): array
    {
        self::assertSame(1, preg_match('~<style>(.*?)</style>~s', (string) file_get_contents($file), $m));
        preg_match_all('/(\.[a-z0-9-]+)\s*\{([^}]*)\}/', $m[1], $rules, PREG_SET_ORDER);
        $out = [];
        foreach ($rules as [, $selector, $body]) {
            foreach (array_filter(array_map('trim', explode(';', $body))) as $decl) {
                [$prop, $value] = array_map('trim', explode(':', $decl, 2));
                $out[$selector][$prop] = $value;
            }
        }

        return $out;
    }

    private static function isGrey(string $hex): bool
    {
        $hex = ltrim($hex, '#');

        return strlen($hex) === 6 && substr($hex, 0, 2) === substr($hex, 2, 2) && substr($hex, 2, 2) === substr($hex, 4, 2);
    }

    private static function contrast(string $a, string $b): float
    {
        $l = static function (string $hex): float {
            $hex = ltrim($hex, '#');
            $c = array_map(static function (string $part): float {
                $v = hexdec($part) / 255;

                return $v <= 0.03928 ? $v / 12.92 : (($v + 0.055) / 1.055) ** 2.4;
            }, str_split($hex, 2));

            return 0.2126 * $c[0] + 0.7152 * $c[1] + 0.0722 * $c[2];
        };
        [$hi, $lo] = [max($l($a), $l($b)), min($l($a), $l($b))];

        return ($hi + 0.05) / ($lo + 0.05);
    }
}
