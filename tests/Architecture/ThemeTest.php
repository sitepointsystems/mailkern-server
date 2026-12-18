<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use PHPUnit\Framework\TestCase;

/**
 * The palette of the admin UI (work item #740), read from resources/css/app.css: every text colour stays above
 * 4.5:1 (WCAG AA for body text) on every surface it is drawn on, in the light theme and in the dark one; the two
 * dark blocks (an explicit choice and the system's) declare the same properties; motion is switched off for
 * people who asked their system for less, and the folded sidebar applies only on a wide screen.
 */
final class ThemeTest extends TestCase
{
    private const string CSS = __DIR__ . '/../../resources/css/app.css';

    /** Text colours and the surfaces they sit on: the page, a card, a hover or table row, a tinted chip. */
    private const array TEXT = ['ink-900', 'ink-700', 'ink-500', 'brand-700', 'ok-fg', 'warn-fg', 'bad-fg', 'info-fg'];
    private const array SURFACES = ['surface', 'ink-50', 'ink-100'];
    /** Each status text on its own tint (badges, alerts, the active sidebar link). */
    private const array PAIRS = [['ok-fg', 'ok-bg'], ['warn-fg', 'warn-bg'], ['bad-fg', 'bad-bg'], ['info-fg', 'info-bg'], ['brand-700', 'brand-50'], ['ink-700', 'ink-100'], ['ink-500', 'ink-100']];

    public function testEveryTextColourKeepsItsContrastInBothThemes(): void
    {
        foreach (['light' => $this->light(), 'dark' => $this->dark()] as $theme => $colours) {
            $pairs = self::PAIRS;
            foreach (self::TEXT as $text) {
                foreach (self::SURFACES as $surface) {
                    $pairs[] = [$text, $surface];
                }
            }
            foreach ($pairs as [$fg, $bg]) {
                self::assertArrayHasKey($fg, $colours, "$theme: --color-$fg is defined");
                self::assertArrayHasKey($bg, $colours, "$theme: --color-$bg is defined");
                $ratio = self::contrast($colours[$fg], $colours[$bg]);
                self::assertGreaterThanOrEqual(4.5, $ratio, sprintf('%s: %s (%s) on %s (%s) is %.2f:1', $theme, $fg, $colours[$fg], $bg, $colours[$bg], $ratio));
            }
            // White text on the primary button.
            self::assertGreaterThanOrEqual(4.5, self::contrast('#ffffff', $colours['brand-600']), "$theme: white on brand-600");
        }
    }

    public function testTheTwoDarkBlocksDeclareTheSameProperties(): void
    {
        $css = (string) file_get_contents(self::CSS);
        self::assertSame(1, preg_match('/:root\[data-theme="dark"\]\s*\{([^}]*)\}/', $css, $explicit));
        self::assertSame(1, preg_match('/:root:not\(\[data-theme="light"\]\)\s*\{([^}]*)\}/', $css, $system));
        $props = static fn (string $block): array => array_map('trim', array_filter(explode(';', $block), static fn (string $d): bool => trim($d) !== ''));
        self::assertSame($props($explicit[1]), $props($system[1]), 'The dark theme chosen and the dark theme of the system are the same palette.');
        self::assertNotEmpty($props($explicit[1]));
    }

    /** #1490: the dark theme's greys are neutral black, with no blue cast (red, green and blue the same). */
    public function testTheDarkGreysAreNeutral(): void
    {
        $dark = $this->dark();
        foreach (['ink-900', 'ink-700', 'ink-500', 'ink-300', 'ink-100', 'ink-50', 'surface', 'code-bg', 'code-fg'] as $name) {
            [$r, $g, $b] = str_split(ltrim($dark[$name], '#'), 2);
            self::assertTrue($r === $g && $g === $b, "dark $name ({$dark[$name]}) is a neutral grey");
        }
        self::assertMatchesRegularExpression('/--dark-overlay:\s*rgb\(0 0 0 \/ \d+%\);/', (string) file_get_contents(self::CSS), 'The dark modal veil is black.');
    }

    public function testMotionStopsForReduceMotionAndTheFoldedSidebarIsForWideScreensOnly(): void
    {
        $css = (string) file_get_contents(self::CSS);
        self::assertMatchesRegularExpression('/@media \(prefers-reduced-motion: no-preference\)\s*\{[^@]*\.modal-panel\s*\{\s*animation:/', $css, 'Dialogs move in only for people who did not ask for less motion.');
        self::assertMatchesRegularExpression('/@media \(prefers-reduced-motion: reduce\)\s*\{\s*\*, \*::before, \*::after\s*\{[^}]*animation-duration: 0\.01ms !important;[^}]*transition-duration: 0\.01ms !important;/', $css, 'Reduce motion stops every animation and transition.');
        self::assertMatchesRegularExpression('/@media \(min-width: 48rem\)\s*\{\s*:root\[data-nav-collapsed\] #main-nav \{ display: none; \}/', $css, 'The folded sidebar applies on a wide screen; a phone keeps its sheet.');
    }

    /** @return array<string, string> the light theme's colours by name, e.g. ['ink-500' => '#576579'] */
    private function light(): array
    {
        $css = (string) file_get_contents(self::CSS);
        self::assertSame(1, preg_match('/@theme\s*\{(.*?)\n\}/s', $css, $theme));
        preg_match_all('/--color-([a-z0-9-]+):\s*(#[0-9a-f]{6})\s*;/i', $theme[1], $m, PREG_SET_ORDER);
        $out = [];
        foreach ($m as [, $name, $hex]) {
            $out[$name] = strtolower($hex);
        }
        return $out;
    }

    /** @return array<string, string> the dark theme: the light colours with the --dark-… overrides laid over them */
    private function dark(): array
    {
        $css = (string) file_get_contents(self::CSS);
        preg_match_all('/--dark-([a-z0-9-]+):\s*(#[0-9a-f]{6})\s*;/i', $css, $m, PREG_SET_ORDER);
        $out = $this->light();
        foreach ($m as [, $name, $hex]) {
            $out[$name] = strtolower($hex);
        }
        return $out;
    }

    private static function contrast(string $a, string $b): float
    {
        $la = self::luminance($a);
        $lb = self::luminance($b);
        return (max($la, $lb) + 0.05) / (min($la, $lb) + 0.05);
    }

    private static function luminance(string $hex): float
    {
        $channels = array_map(static function (string $pair): float {
            $c = hexdec($pair) / 255;
            return $c <= 0.03928 ? $c / 12.92 : (($c + 0.055) / 1.055) ** 2.4;
        }, str_split(ltrim($hex, '#'), 2));
        return 0.2126 * $channels[0] + 0.7152 * $channels[1] + 0.0722 * $channels[2];
    }
}
