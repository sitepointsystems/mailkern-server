<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Http\Router;
use Mailkern\Kernel\Clock;
use Mailkern\Shared\RateLimit\RateLimiter;
use Mailkern\Ui\Favicon;

/**
 * GET /oauth/google/callback on the Mailkern host (work item #1036): where Google sends the person back after a
 * sign-in that LinkedAccount/signIn started. It is the redirect address the person registers in their own OAuth client.
 *
 * - No session is needed: the state in the address is the sign-in's handle. It is taken once, for 10 minutes.
 * - LinkedAccountOAuth finishes the sign-in, and the page says in plain words how it ended. The webmail, which opened
 *   Google in another tab, learns it from LinkedAccount/signInStatus.
 * - The page quotes nothing from the address but the account's own address, escaped. Its headers keep it out of
 *   frames, caches and Referer headers, so the code never travels further.
 * - It is public, so each client address may call it LIMIT times a minute (#1073). Over that the page is a 429 with
 *   Retry-After and the same headers, and nothing is looked up. Without Redis to count, it is not limited.
 */
final class GoogleOAuthCallback
{
    public const int LIMIT = 30;
    private const int WINDOW_SECONDS = 60;

    public function __construct(
        private readonly LinkedAccountOAuth $oauth,
        private readonly RateLimiter $limiter,
        private readonly Clock $clock,
    ) {
    }

    public function register(Router $router): void
    {
        $router->add('GET', GoogleOAuth::CALLBACK_PATH, fn (Request $r): Response => $this->handle($r));
    }

    public function handle(Request $r): Response
    {
        try {
            [$allowed, , $reset] = $this->limiter->hit('oauth-callback:' . $r->ip, self::LIMIT, self::WINDOW_SECONDS, $this->clock->now()->getTimestamp());
        } catch (\Throwable) {
            [$allowed, $reset] = [true, 0];
        }
        if (!$allowed) {
            return self::page('Too many tries', 'This address has come back from Google too often in the last minute. Wait a minute, then start the sign-in again from Mailkern.', 429)
                ->withHeader('Retry-After', (string) $reset);
        }
        $text = static fn (string $name): ?string => is_string($r->query[$name] ?? null) ? $r->query[$name] : null;
        $outcome = $this->oauth->complete($text('state'), $text('code'), $text('error'));
        if ($outcome['linked']) {
            $title = 'The account is linked';
            $said = 'Your Google account ' . ($outcome['address'] ?? '') . ' is linked to your mailbox.';
            // #1418: a calendar that was wanted and not allowed is said here too; the mail is linked all the same
            if (($outcome['calendar'] ?? null) === LinkedAccountCalendar::SCOPE_MISSING) {
                $said .= ' ' . LinkedAccountCalendar::WORDS[LinkedAccountCalendar::SCOPE_MISSING];
            }
            $said .= ' You can close this tab and go back to Mailkern.';
            $status = 200;
        } else {
            $title = 'The account was not linked';
            $said = LinkedAccountOAuth::REASONS[$outcome['reason'] ?? 'unknown'] ?? LinkedAccountOAuth::REASONS['google_refused'];
            $said .= ' You can close this tab and go back to Mailkern.';
            $status = in_array($outcome['reason'], ['unknown', 'expired'], true) ? 400 : 200;
        }
        return self::page($title, $said, $status);
    }

    /** The page, with the headers that keep it out of frames, caches and Referer headers. */
    private static function page(string $title, string $said, int $status): Response
    {
        $html = '<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">'
            . '<meta name="robots" content="noindex">' . Favicon::LINK . '<title>' . self::e($title) . ' · Mailkern</title></head>'
            . '<body><main><h1>' . self::e($title) . '</h1><p>' . self::e($said) . '</p></main></body></html>';
        return Response::html($html, $status)
            ->withHeader('Referrer-Policy', 'no-referrer')
            ->withHeader('Cache-Control', 'no-store')
            ->withHeader('Content-Security-Policy', "default-src 'none'; img-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'");
    }

    private static function e(string $s): string
    {
        return htmlspecialchars($s, ENT_QUOTES | ENT_SUBSTITUTE | ENT_HTML5, 'UTF-8');
    }
}
