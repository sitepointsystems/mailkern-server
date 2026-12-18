<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Webmail;

/**
 * Checks how the web client is served (work item #688, docs/OPERATIONS.md "Serve the web client"): the security
 * headers, the cache rules, the client's own routes, and, on the mail host behind the proxy, that /jmap/ and
 * /.well-known/jmap reach mk-mail on the same origin. bin/webmail-check runs it over HTTP; the unit test runs it on
 * recorded answers.
 *
 * Two places it can look:
 * - **the mail host** (the default): https://<mail host>, through the proxy. The JMAP paths must be mk-mail's
 *   answers (a 401 with a challenge, the sign-in's JSON 401), never the client's page or the webmail's 404.
 * - **the container itself** (direct): http://127.0.0.1:<WEBMAIL_PUBLISH>. The JMAP paths must be the webmail's
 *   404, and /healthz answers ok.
 *
 * Nothing is signed in and no password is sent. Every check is ok or fail.
 */
final class WebmailCheck
{
    public const string OK = 'ok';
    public const string FAIL = 'fail';

    /** The CSP directives the client depends on, each exactly as served. */
    public const array CSP_REQUIRED = [
        "default-src 'none'",
        "script-src 'self'",
        "connect-src 'self'",
        "frame-ancestors 'none'",
        "base-uri 'none'",
        "object-src 'none'",
    ];

    /** The headers every page and file of the client carries, with the value each must have. */
    public const array HEADERS_REQUIRED = [
        'x-content-type-options' => 'nosniff',
        'referrer-policy' => 'no-referrer',
        'x-frame-options' => 'DENY',
    ];

    public const string IMMUTABLE = 'public, max-age=31536000, immutable';

    /**
     * @param \Closure(string, string): ?array{status: int, headers: array<string, string>, body: string} $http
     *        a request (method, absolute URL) and its answer with lower-case header names, or null when it failed
     */
    public function __construct(private readonly \Closure $http)
    {
    }

    /**
     * @return list<array{check: string, status: string, detail: string}>
     */
    public function run(string $base, bool $direct): array
    {
        $base = rtrim($base, '/');
        $results = [];
        $add = static function (string $check, bool $ok, string $detail) use (&$results): void {
            $results[] = ['check' => $check, 'status' => $ok ? self::OK : self::FAIL, 'detail' => $detail];
        };

        $entry = $this->get("$base/");
        if ($entry === null) {
            $add('entry page', false, "$base/ did not answer");
            return $results;
        }
        $add('entry page', $entry['status'] === 200 && str_starts_with($entry['headers']['content-type'] ?? '', 'text/html'),
            "GET / answered {$entry['status']} " . ($entry['headers']['content-type'] ?? 'without a type'));
        $add('entry page is asked again', ($entry['headers']['cache-control'] ?? '') === 'no-cache',
            'Cache-Control: ' . ($entry['headers']['cache-control'] ?? 'none') . ' (want no-cache, so a deploy takes effect at the next load)');
        $this->securityHeaders('entry page', $entry, $add);

        $scripts = [];
        preg_match_all('/<script\b[^>]*>/i', $entry['body'], $tags);
        foreach ($tags[0] as $tag) {
            $scripts[] = preg_match('/\ssrc\s*=/i', $tag) === 1;
        }
        $add('no inline script', $scripts !== [] && !in_array(false, $scripts, true),
            $scripts === [] ? 'the entry page loads no script' : count(array_filter($scripts, static fn (bool $s): bool => !$s)) . ' inline <script> of ' . count($scripts));

        preg_match_all('#(?:src|href)="(/assets/[^"?\#]+)"#', $entry['body'], $assets);
        $asset = $assets[1][0] ?? null;
        if ($asset === null) {
            $add('hashed file cached for a year', false, 'the entry page names no file under /assets/');
        } else {
            $file = $this->get($base . $asset);
            $add('hashed file cached for a year', $file !== null && $file['status'] === 200 && ($file['headers']['cache-control'] ?? '') === self::IMMUTABLE,
                $file === null ? "$asset did not answer" : "GET $asset answered {$file['status']}, Cache-Control: " . ($file['headers']['cache-control'] ?? 'none'));
            if ($file !== null) {
                $this->securityHeaders('hashed file', $file, $add);
            }
        }

        $missing = $this->get("$base/assets/webmail-check-missing-00000000.js");
        $add('missing file is a 404 not cached', $missing !== null && $missing['status'] === 404 && ($missing['headers']['cache-control'] ?? '') === 'no-store',
            $missing === null ? 'no answer' : "answered {$missing['status']}, Cache-Control: " . ($missing['headers']['cache-control'] ?? 'none') . ' (want 404, no-store; never the entry page)');

        $route = $this->get("$base/webmail-check/a/client/route");
        $add("client route gets the entry page", $route !== null && $route['status'] === 200 && $route['body'] === $entry['body'],
            $route === null ? 'no answer' : "a path of the client's own answered {$route['status']}" . ($route['body'] === $entry['body'] ? ' with the entry page' : ' with something else'));

        $post = ($this->http)('POST', "$base/");
        $add('only GET and HEAD', $post !== null && $post['status'] === 405, $post === null ? 'no answer' : "POST / answered {$post['status']} (want 405)");

        $wellKnown = $this->get("$base/.well-known/jmap");
        $auth = $this->get("$base/jmap/auth/session");
        if ($direct) {
            $health = $this->get("$base/healthz");
            $add('health check', $health !== null && $health['status'] === 200 && trim($health['body']) === 'ok', $health === null ? 'no answer' : "GET /healthz answered {$health['status']}");
            $add("JMAP paths are not the client's", $wellKnown !== null && $wellKnown['status'] === 404 && $auth !== null && $auth['status'] === 404,
                'the container answers /.well-known/jmap ' . ($wellKnown['status'] ?? 'nothing') . ' and /jmap/auth/session ' . ($auth['status'] ?? 'nothing') . ' (want 404 for both: the proxy sends them to mk-mail)');
            return $results;
        }

        $challenge = $wellKnown['headers']['www-authenticate'] ?? '';
        $add('/.well-known/jmap reaches mk-mail', $wellKnown !== null && $wellKnown['status'] === 401 && $challenge !== '',
            $wellKnown === null ? 'no answer' : "answered {$wellKnown['status']}" . ($challenge !== '' ? ' with a challenge' : ' without a challenge') . ' (want 401 from mk-mail; 404 means the proxy sends it to the webmail)');
        $authJson = $auth !== null && str_contains($auth['headers']['content-type'] ?? '', 'json');
        $add('browser sign-in on the same origin', $auth !== null && $auth['status'] === 401 && $authJson,
            $auth === null ? 'no answer' : "/jmap/auth/session answered {$auth['status']} " . ($auth['headers']['content-type'] ?? '')
            . ' (want 401 JSON: signed out. 404 HTML: the proxy sends /jmap/ to the webmail; 404 JSON: mk-mail has no MK_MAIL_CONTROL_PLANE_URL)');

        return $results;
    }

    /** @return ?array{status: int, headers: array<string, string>, body: string} */
    private function get(string $url): ?array
    {
        return ($this->http)('GET', $url);
    }

    /**
     * @param array{status: int, headers: array<string, string>, body: string} $answer
     * @param \Closure(string, bool, string): void $add
     */
    private function securityHeaders(string $what, array $answer, \Closure $add): void
    {
        $csp = $answer['headers']['content-security-policy'] ?? '';
        $directives = array_map('trim', explode(';', $csp));
        $absent = array_values(array_diff(self::CSP_REQUIRED, $directives));
        $add("$what: content security policy", $csp !== '' && $absent === [],
            $csp === '' ? 'no Content-Security-Policy' : ($absent === [] ? 'has ' . implode(', ', self::CSP_REQUIRED) : 'lacks ' . implode(', ', $absent)));
        $wrong = [];
        foreach (self::HEADERS_REQUIRED as $name => $value) {
            if (($answer['headers'][$name] ?? '') !== $value) {
                $wrong[] = "$name: " . ($answer['headers'][$name] ?? 'none') . " (want $value)";
            }
        }
        $add("$what: security headers", $wrong === [], $wrong === [] ? 'nosniff, no-referrer, DENY' : implode('; ', $wrong));
    }
}
