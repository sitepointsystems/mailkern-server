<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use PHPUnit\Framework\TestCase;

/**
 * The sign-in page's look (work item #1447), read from resources/css/signin.css: the mailkern.com tokens the
 * webmail's sign-in uses (#1443, direction A), the text pairs of the plan above 4.5:1 (WCAG AA) in both themes, the
 * two dark blocks (an explicit choice and the system's) the same, a 2 px focus ring, the spinner still for reduce
 * motion, and the stylesheet built into the admin UI's.
 */
final class SignInLookTest extends TestCase
{
    private const string CSS = __DIR__ . '/../../resources/css/signin.css';

    /** The tokens of the webmail's sign-in (mailkern-client apps/web/src/signin.css), the same values here. */
    private const array LIGHT = ['bg' => '#fafaf7', 'text' => '#111318', 'muted' => '#646b77', 'accent' => '#5b45f0', 'accent-ink' => '#ffffff', 'danger' => '#b42318'];
    private const array DARK = ['bg' => '#0b0c0f', 'text' => '#eef0f3', 'muted' => '#858d9a', 'accent' => '#8b7bff', 'accent-ink' => '#0b0c0f', 'danger' => '#ff8a8a'];

    /** Text on the surface it is drawn on. */
    private const array PAIRS = [['text', 'bg'], ['text-2', 'bg'], ['muted', 'bg'], ['muted', 'bg-2'], ['text', 'surface'], ['text-2', 'surface-2'], ['accent', 'bg'], ['accent-ink', 'accent'], ['danger', 'bg'], ['danger', 'surface']];

    public function testTheTokensAreTheWebmailSignInsAndKeepTheirContrast(): void
    {
        foreach (['light' => [$this->light(), self::LIGHT], 'dark' => [$this->dark(), self::DARK]] as $theme => [$tokens, $expected]) {
            foreach ($expected as $name => $value) {
                self::assertSame($value, $tokens[$name] ?? null, "$theme: --si-$name is the webmail sign-in's");
            }
            foreach (self::PAIRS as [$fg, $bg]) {
                $ratio = self::contrast($tokens[$fg], $tokens[$bg]);
                self::assertGreaterThanOrEqual(4.5, $ratio, sprintf('%s: %s (%s) on %s (%s) is %.2f:1', $theme, $fg, $tokens[$fg], $bg, $tokens[$bg], $ratio));
            }
        }
    }

    public function testTheTwoDarkBlocksAreTheSame(): void
    {
        $css = (string) file_get_contents(self::CSS);
        self::assertSame(1, preg_match('/:root\[data-theme="dark"\] \.si-page\s*\{([^}]*)\}/', $css, $explicit));
        self::assertSame(1, preg_match('/@media \(prefers-color-scheme: dark\)\s*\{\s*:root:not\(\[data-theme="light"\]\) \.si-page\s*\{([^}]*)\}/', $css, $system));
        self::assertSame(self::declarations($explicit[1]), self::declarations($system[1]));
        self::assertCount(19, self::declarations($explicit[1]));
    }

    public function testFocusShowsAndTheSpinnerStandsStillForReduceMotion(): void
    {
        $css = (string) file_get_contents(self::CSS);
        self::assertMatchesRegularExpression('/\.si-page \.si-input:focus-visible\s*\{\s*outline: 2px solid var\(--si-accent\);/', $css);
        self::assertMatchesRegularExpression('/\.si-page a:focus-visible,\s*\.si-button:focus-visible\s*\{\s*outline: 2px solid var\(--si-accent\);/', $css);
        self::assertMatchesRegularExpression('/@media \(prefers-reduced-motion: reduce\)\s*\{\s*\.si-spin\s*\{\s*animation: none;/', $css);
        self::assertStringNotContainsString('@layer', $css, 'Unlayered, so the admin UI\'s base and component layers do not override it.');
    }

    public function testTheAdminStylesheetBuildsItIn(): void
    {
        self::assertStringContainsString('@import "./signin.css";', (string) file_get_contents(__DIR__ . '/../../resources/css/app.css'));
    }

    /** @return array<string, string> the light tokens by name, e.g. ['muted' => '#646b77'] */
    private function light(): array
    {
        self::assertSame(1, preg_match('/^\.si-page\s*\{([^}]*)\}/m', (string) file_get_contents(self::CSS), $block));
        return self::tokens($block[1]);
    }

    /** @return array<string, string> */
    private function dark(): array
    {
        self::assertSame(1, preg_match('/:root\[data-theme="dark"\] \.si-page\s*\{([^}]*)\}/', (string) file_get_contents(self::CSS), $block));
        return self::tokens($block[1]) + $this->light();
    }

    /** @return array<string, string> */
    private static function tokens(string $block): array
    {
        preg_match_all('/--si-([a-z0-9-]+):\s*(#[0-9a-f]{6});/', $block, $m);
        return array_combine($m[1], $m[2]);
    }

    /** @return list<string> */
    private static function declarations(string $block): array
    {
        return array_values(array_map('trim', array_filter(explode(';', $block), static fn (string $d): bool => trim($d) !== '')));
    }

    private static function contrast(string $a, string $b): float
    {
        [$l1, $l2] = [self::luminance($a), self::luminance($b)];
        return (max($l1, $l2) + 0.05) / (min($l1, $l2) + 0.05);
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
