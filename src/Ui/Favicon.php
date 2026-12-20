<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Http\Router;

/**
 * The favicon (work item #1440): the Mailkern icon tile, served by the front controller at /favicon.svg so it is
 * there wherever the app runs (nginx hands every path that is not a file in public/ to index.php). The bytes are
 * favicon.svg next to this class, the owner's final asset as it is, never redrawn. Every page with a <head> links it:
 * layout.twig, and the standalone pages of MailServer\ClientSetup and MailServer\Linked\GoogleOAuthCallback.
 */
final class Favicon
{
    public const string PATH = '/favicon.svg';

    /** The <link> every page with a <head> carries. */
    public const string LINK = '<link rel="icon" type="image/svg+xml" href="' . self::PATH . '">';

    public static function register(Router $router): void
    {
        $router->add('GET', self::PATH, static fn (Request $r): Response => self::response());
    }

    public static function svg(): string
    {
        return (string) file_get_contents(__DIR__ . '/favicon.svg');
    }

    public static function response(): Response
    {
        // A year: the asset is final, and a browser asks for a favicon on every page it opens.
        return new Response(200, self::svg(), [
            'Content-Type' => 'image/svg+xml',
            'Cache-Control' => 'public, max-age=31536000',
            'X-Content-Type-Options' => 'nosniff',
            'Content-Security-Policy' => "default-src 'none'",
        ]);
    }
}
