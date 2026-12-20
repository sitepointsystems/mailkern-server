<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\MailServer\ClientSetup\SetupProfiles;
use Mailkern\MailServer\Linked\GoogleOAuth;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Ui\Favicon;

/**
 * The logo and the favicon (work item #1440): the folded-band MK mark inline beside the wordmark "mailkern" in the
 * shell, its colours following the theme, and the icon tile as the favicon of every page with a <head>.
 */
final class LogoTest extends AppTestCase
{
    /** The owner's final mark: three neutral bands, then two accent bands, in this order. */
    private const array NEUTRAL = ['8,36 22,50 22,80 8,80', '36,44 64,16 64,80 50,80 50,50 36,64', '64,60 74,50 104,80 84,80'];
    private const array ACCENT = ['8,16 36,44 36,64 8,36', '64,40 88,16 108,16 64,60'];

    private const string TILE = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 128 128"><rect width="128" height="128" rx="28" fill="#0b0c0f"/><g transform="translate(8.3 17.9) scale(0.96)"><polygon points="8,36 22,50 22,80 8,80" fill="#ffffff"/><polygon points="36,44 64,16 64,80 50,80 50,50 36,64" fill="#ffffff"/><polygon points="64,60 74,50 104,80 84,80" fill="#ffffff"/><polygon points="8,16 36,44 36,64 8,36" fill="#8b7bff"/><polygon points="64,40 88,16 108,16 64,60" fill="#8b7bff"/></g></svg>';

    public function testTheShellShowsTheMarkAndTheLowercaseWordmarkInsideTheNamedLink(): void
    {
        // Signed in: the logo is in the sidebar header. Signed out (the sign-in page): in the page header.
        foreach ([
            'sidebar' => [$this->browser($this->operatorSession(), 'GET', '/dashboard'), '//aside//a[@aria-label="Mailkern, home"]'],
            'sign-in' => [$this->guest('/sign-in'), '//header//a[@aria-label="Mailkern"]'],
        ] as $where => [$page, $link]) {
            self::assertSame(200, $page->status, "$where: {$page->body}");
            $x = $this->dom($page);
            self::assertSame(1, $x->query($link)->length, "$where: one link to the start, named Mailkern");
            $logo = "$link/*[@data-logo]";
            self::assertSame(['mailkern'], $this->texts($x, "$logo/*[@data-logo-wordmark]"), "$where: the wordmark is lowercase");
            self::assertSame('mailkern', trim((string) $x->query($logo)->item(0)?->textContent), "$where: the mark adds no text");
            self::assertSame(0, $x->query("$logo//*[contains(@class, 'text-brand-600')]")->length, "$where: one colour, not the old two");

            $svg = "$logo/*[local-name()='svg'][@data-logo-mark]";
            self::assertSame('true', $x->query("$svg/@aria-hidden")->item(0)?->nodeValue, "$where: the mark is decorative");
            self::assertStringContainsString('viewBox="6 14 104 68"', $page->body, "$where: the mark's own view box");
            self::assertSame(self::NEUTRAL, $this->points($x, "$svg/*[local-name()='g'][contains(@class, 'logo-neutral')]"), "$where: the three neutral bands");
            self::assertSame(self::ACCENT, $this->points($x, "$svg/*[local-name()='g'][contains(@class, 'logo-accent')]"), "$where: the two accent bands");
            self::assertSame(5, $x->query("$svg//*[local-name()='polygon']")->length, "$where: five polygons, no more");
        }
    }

    public function testTheMarkColoursFollowTheThemeWithTheWebsitesColours(): void
    {
        $css = (string) file_get_contents(dirname(__DIR__, 2) . '/resources/css/app.css');
        self::assertStringContainsString('.logo-mark { --logo-neutral: #111318; --logo-accent: #5b45f0;', $css, 'Light by default');
        self::assertStringContainsString(':root[data-theme="dark"] .logo-mark { --logo-neutral: #ffffff; --logo-accent: #8b7bff; }', $css, 'The dark theme chosen');
        self::assertStringContainsString(':root:not([data-theme="light"]) .logo-mark { --logo-neutral: #ffffff; --logo-accent: #8b7bff; }', $css, 'The system dark theme');
        self::assertStringContainsString('.logo-mark .logo-neutral { fill: var(--logo-neutral); }', $css);
        self::assertStringContainsString('.logo-mark .logo-accent { fill: var(--logo-accent); }', $css);
    }

    public function testEveryPageWithAHeadLinksTheFaviconAndItIsTheTile(): void
    {
        $pages = [
            'app shell' => $this->browser($this->operatorSession(), 'GET', '/dashboard'),
            'sign-in' => $this->guest('/sign-in'),
            'error page' => $this->browser($this->operatorSession(), 'GET', '/tenants/ten_doesnotexist'),
            'client set-up page' => $this->guest(SetupProfiles::PATH . 'no-such-token'),
            'Google callback page' => $this->guest(GoogleOAuth::CALLBACK_PATH, ['state' => 'no-such-state', 'code' => 'x']),
        ];
        foreach ($pages as $where => $page) {
            self::assertStringContainsString('<head>', $page->body, "$where has a head");
            self::assertSame(['/favicon.svg'], $this->values($this->dom($page), '//head/link[@rel="icon"][@type="image/svg+xml"]/@href'), "$where links the favicon");
            $csp = $page->headers['Content-Security-Policy'] ?? '';
            self::assertTrue(str_contains($csp, "img-src 'self'") || !str_contains($csp, "default-src 'none'"), "$where: its policy lets the icon load ($csp)");
        }

        foreach (['GET', 'HEAD'] as $method) {
            $icon = $this->guest(Favicon::PATH, [], $method);
            self::assertSame(200, $icon->status, $method);
            self::assertSame('image/svg+xml', $icon->headers['Content-Type']);
            self::assertSame('public, max-age=31536000', $icon->headers['Cache-Control']);
            self::assertSame(self::TILE . "\n", $icon->body, 'The tile, byte for byte as the vault file (which ends with a newline)');
        }
    }

    /** @param array<string, string> $query */
    private function guest(string $path, array $query = [], string $method = 'GET'): Response
    {
        return $this->services->httpKernel()->handle(new Request($method, $path, 'req-logo', [], $query));
    }

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        $out = [];
        foreach ($x->query($query) ?: [] as $node) {
            $out[] = trim((string) preg_replace('/\s+/', ' ', (string) $node->textContent));
        }
        return $out;
    }

    /** @return list<string> */
    private function values(\DOMXPath $x, string $query): array
    {
        $out = [];
        foreach ($x->query($query) ?: [] as $node) {
            $out[] = (string) $node->nodeValue;
        }
        return $out;
    }

    /** @return list<string> */
    private function points(\DOMXPath $x, string $group): array
    {
        return $this->values($x, "$group/*[local-name()='polygon']/@points");
    }
}
