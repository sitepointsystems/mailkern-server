<?php

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use PHPUnit\Framework\TestCase;

/**
 * Rules of the quality bar for the admin UI that can be checked in the source: no browser dialogs,
 * sentence case, destructive actions only in kebab menus, and pages that reach data only through the
 * API operations.
 */
final class UiRulesTest extends TestCase
{
    private const string ROOT = __DIR__ . '/../..';

    /** Names of products of more than one word, written as their makers write them. */
    private const array PRODUCT_NAMES = ['Online Archive'];

    public function testNoBrowserDialogsAnywhere(): void
    {
        foreach ($this->files(['templates', 'resources/js'], ['twig', 'js']) as $file) {
            $code = (string) file_get_contents($file);
            self::assertDoesNotMatchRegularExpression('/(?<![\w.$])(window\.)?(alert|confirm|prompt)\s*\(/', $code, "$file uses a browser dialog; use an in-app modal.");
            self::assertStringNotContainsString('onclick=', $code, "$file uses an inline handler; the CSP blocks inline scripts.");
            self::assertStringNotContainsString('<script>', $code, "$file has an inline script.");
        }
    }

    public function testHeadingsButtonsAndLabelsAreInSentenceCase(): void
    {
        $checked = 0;
        foreach ($this->files(['templates'], ['twig']) as $file) {
            $code = (string) file_get_contents($file);
            // A second label of the same control (the sign-in button's "Signing in…", #1447) is its own phrase: it is
            // taken out of the control's text and checked by itself.
            preg_match_all('#<span\b[^>]*\bdata-alt-label\b[^>]*>(.*?)</span>#s', $code, $alternatives);
            $code = (string) preg_replace('#<span\b[^>]*\bdata-alt-label\b[^>]*>.*?</span>#s', ' ', $code);
            preg_match_all('#<(h[1-3]|button|label|th|legend)\b[^>]*>(.*?)</\1>#s', $code, $matches);
            foreach (array_merge($matches[2], $alternatives[1]) as $inner) {
                $text = trim((string) preg_replace(['/\{[{%#].*?[}%#]\}/s', '/<[^>]+>/', '/\s+/'], [' ', ' ', ' '], $inner));
                // a product's name of more than one word keeps its capitals (#1117: Microsoft's "Online Archive")
                $words = array_values(array_filter(explode(' ', str_replace(self::PRODUCT_NAMES, 'Microsoft', $text)), static fn (string $w): bool => preg_match('/^[A-Za-z]/', $w) === 1));
                foreach (array_slice($words, 1) as $word) {
                    self::assertFalse(preg_match('/^[A-Z][a-z]+$/', $word) === 1 && !in_array($word, ['Mailkern', 'API', 'UTC', 'MCP', 'Microsoft'], true), "$file: \"$text\" is not in sentence case (\"$word\").");
                }
                $checked++;
            }
        }
        foreach ($this->files(['src/Ui'], ['php']) as $file) {
            preg_match_all("/'(?:label|title|singular|plural)'\s*=>\s*'([^']+)'|(?:label|title):\s*'([^']+)'/", (string) file_get_contents($file), $matches);
            foreach (array_filter(array_merge($matches[1], $matches[2])) as $text) {
                foreach (array_slice(explode(' ', $text), 1) as $word) {
                    self::assertFalse(preg_match('/^[A-Z][a-z]+$/', $word) === 1 && !in_array($word, ['Mailkern', 'UTC'], true), "$file: \"$text\" is not in sentence case.");
                }
                $checked++;
            }
        }
        self::assertGreaterThan(40, $checked);
    }

    public function testDestructiveControlsAreOnlyBuiltByTheKebabMacro(): void
    {
        foreach ($this->files(['templates'], ['twig']) as $file) {
            $code = (string) file_get_contents($file);
            if (str_ends_with($file, 'components/macros.twig')) {
                continue;
            }
            self::assertStringNotContainsString('data-modal-url', $code, "$file opens a modal outside a kebab menu.");
            if (!str_contains($file, '/modals/')) {
                self::assertDoesNotMatchRegularExpression('#<form[^>]+action="[^"]*(delete|restore|revoke)#', $code, "$file has a destructive form outside a modal.");
            }
        }
    }

    /**
     * The owner's bug: a row menu inside a card with overflow-x-auto was clipped and gave the card scrollbars
     * when the table was short. Row menus are rendered only in the `menus` block, which layout.twig puts
     * in #kebab-layer straight under <body>; the menu is position: fixed and placed by app.js from its button.
     */
    public function testRowMenusAreRenderedOutsideEveryOverflowBox(): void
    {
        $calls = 0;
        foreach ($this->files(['templates'], ['twig']) as $file) {
            $code = (string) file_get_contents($file);
            if (str_ends_with($file, 'components/macros.twig')) {
                self::assertSame(1, preg_match('/\{% macro kebab_menu\(.*?\{% endmacro %\}/s', $code, $macro));
                self::assertDoesNotMatchRegularExpression('/overflow/', $macro[0], 'The menu itself must not set an overflow rule on its container.');
                self::assertDoesNotMatchRegularExpression('/\{% macro kebab\(/', $code, 'The old one-piece kebab macro rendered the menu inside the row.');
                continue;
            }
            $outsideMenus = (string) preg_replace('/\{% block menus %\}.*?\{% endblock %\}/s', '', $code);
            self::assertStringNotContainsString('kebab_menu(', $outsideMenus, "$file renders a row menu outside the `menus` block, where a card or table could clip it.");
            $calls += substr_count($code, 'kebab_menu(');
            if (str_contains($code, 'kebab_button(')) {
                self::assertStringContainsString('{% block menus %}', $code, "$file has row buttons but no `menus` block for their menus.");
            }
        }
        self::assertGreaterThanOrEqual(2, $calls, 'The resource list and the sessions list render their menus in the layer.');

        $layout = (string) file_get_contents(self::ROOT . '/templates/layout.twig');
        self::assertMatchesRegularExpression('#</div>\s*<div id="kebab-layer" data-kebab-layer>\{% block menus %\}\{% endblock %\}</div>#', $layout, 'The layer sits straight under <body>, after the page shell.');
        $css = (string) file_get_contents(self::ROOT . '/resources/css/app.css');
        self::assertMatchesRegularExpression('/\.kebab-menu\s*\{\s*@apply fixed\b/', $css, 'The open menu is fixed, so no box around it can clip it or grow.');
        $js = (string) file_get_contents(self::ROOT . '/resources/js/app.js');
        foreach (["getAttribute('aria-controls')", 'getBoundingClientRect', "'Escape'", "'ArrowDown'", "'ArrowUp'", "'Home'", "'End'", "addEventListener('scroll'", "addEventListener('resize'"] as $needle) {
            self::assertStringContainsString($needle, $js, "app.js row menus: $needle");
        }
    }

    public function testUiCodeNeverTouchesTheDatabaseDirectly(): void
    {
        foreach ($this->files(['src/Ui'], ['php']) as $file) {
            $code = (string) file_get_contents($file);
            foreach (['Mailkern\\Db\\', 'Repository', 'Service;', '->db', 'PDO'] as $forbidden) {
                self::assertStringNotContainsString($forbidden, $code, "$file reaches past the API ($forbidden). Pages call operations through UiContext::call.");
            }
        }
    }

    public function testEveryPermanentDeleteNeedsTheNameTypedAndAToken(): void
    {
        $modal = (string) file_get_contents(self::ROOT . '/templates/modals/delete_permanently.twig');
        self::assertStringContainsString('data-confirm-match', $modal);
        self::assertStringContainsString('name="confirm_token"', $modal);
        self::assertMatchesRegularExpression('/data-confirm-submit\s+disabled/', $modal);
        $js = (string) file_get_contents(self::ROOT . '/resources/js/app.js');
        self::assertStringContainsString('data-confirm-match', $js, 'app.js enables the button only when the name matches.');
    }

    /** A reload of a page that answered a POST asks to send the form again, password and all (#1058). */
    public function testThePageReloadsItselfByGetOnly(): void
    {
        $js = (string) file_get_contents(self::ROOT . '/resources/js/app.js');
        self::assertStringContainsString('window.location.replace(window.location.pathname + window.location.search)', $js);
        self::assertDoesNotMatchRegularExpression('/location\s*\.\s*reload\b/', $js, 'app.js asks for the page again by GET, never with reload().');
    }

    /**
     * @param list<string> $dirs
     * @param list<string> $extensions
     * @return list<string>
     */
    private function files(array $dirs, array $extensions): array
    {
        $out = [];
        foreach ($dirs as $dir) {
            $it = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator(self::ROOT . '/' . $dir, \FilesystemIterator::SKIP_DOTS));
            foreach ($it as $file) {
                if (in_array($file->getExtension(), $extensions, true)) {
                    $out[] = str_replace('\\', '/', $file->getPathname());
                }
            }
        }
        sort($out);
        self::assertNotEmpty($out);
        return $out;
    }
}
