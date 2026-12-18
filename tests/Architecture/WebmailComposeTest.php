<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use PHPUnit\Framework\TestCase;
use Symfony\Component\Yaml\Yaml;

/**
 * The web client's static service (work item #688, docs/OPERATIONS.md "Serve the web client"):
 * - in docker-compose.yml, hardened, published on 127.0.0.1 only (a random port unless WEBMAIL_PUBLISH is set), with
 *   a health check, no route of its own and no required setting; a release is built in only from settings that are
 *   empty by default;
 * - its image is the pinned official nginx, run as uid 101, with its own health check;
 * - nginx serves the security headers on every page and file, caches hashed files for a year and nothing else,
 *   refuses every method but GET and HEAD, and answers mk-mail's paths with 404;
 * - the content security policy allows no inline script, no eval and no other origin for scripts or connections;
 * - the placeholder has no inline script or handler, writes no HTML from script, and its hashed names are its hashes;
 * - the runbook's proxy block and the local mail host route the same paths, with / to the web client.
 */
final class WebmailComposeTest extends TestCase
{
    private const string NGINX_IMAGE = '/^nginx:1\.30-alpine@sha256:[0-9a-f]{64}$/';

    public function testTheServiceIsHardenedPublishedOnLoopbackOnlyAndRoutedByNothing(): void
    {
        $webmail = self::service('docker-compose.yml', 'webmail');
        self::assertSame(['context' => './webmail', 'args' => [
            'WEBMAIL_RELEASE_URL' => '${WEBMAIL_RELEASE_URL:-}',
            'WEBMAIL_RELEASE_SHA256' => '${WEBMAIL_RELEASE_SHA256:-}',
        ]], $webmail['build'], 'built from webmail/, a release only from settings that are empty by default');
        self::assertTrue($webmail['read_only']);
        self::assertSame(['ALL'], $webmail['cap_drop']);
        self::assertSame(['no-new-privileges:true'], $webmail['security_opt']);
        self::assertSame(['/tmp:size=16m'], $webmail['tmpfs']);
        self::assertArrayNotHasKey('user', $webmail, 'the image sets uid 101');
        self::assertArrayNotHasKey('volumes', $webmail, 'the files are in the image');
        self::assertArrayNotHasKey('labels', $webmail, 'no proxy route from this file');
        self::assertArrayNotHasKey('environment', $webmail, 'no SERVICE_FQDN marker: a deploy alone exposes nothing');
        self::assertArrayNotHasKey('profiles', $webmail, 'Coolify starts every service; nothing reaches it until the proxy routes the mail host');
        self::assertSame('unless-stopped', $webmail['restart']);

        self::assertSame(['127.0.0.1:${WEBMAIL_PUBLISH:-}:8080'], $webmail['ports']);
        self::assertSame('127.0.0.1::8080', self::interpolate($webmail['ports'][0], []), 'unset: a random port on loopback');
        self::assertSame('127.0.0.1:18080:8080', self::interpolate($webmail['ports'][0], ['WEBMAIL_PUBLISH' => '18080']), 'set: that port, still on loopback only');

        self::assertSame(['CMD', 'wget', '-q', '-O', '/dev/null', 'http://127.0.0.1:8080/healthz'], $webmail['healthcheck']['test']);
    }

    public function testTheImageIsThePinnedNginxAsUid101WithItsOwnHealthCheck(): void
    {
        $dockerfile = self::read('webmail/Dockerfile');
        preg_match_all('/^FROM\s+(\S+)/m', $dockerfile, $from);
        self::assertCount(1, $from[1], 'one stage');
        self::assertMatchesRegularExpression(self::NGINX_IMAGE, $from[1][0], 'the official nginx, stable 1.30, by tag and digest');
        self::assertMatchesRegularExpression('/^USER 101:101$/m', $dockerfile);
        self::assertMatchesRegularExpression('/^HEALTHCHECK .*\n\s+CMD \["wget", "-q", "-O", "\/dev\/null", "http:\/\/127\.0\.0\.1:8080\/healthz"\]$/m', $dockerfile);
        self::assertMatchesRegularExpression('/^ENTRYPOINT \[\]$/m', $dockerfile, 'the image\'s start scripts rewrite /etc/nginx: not run');
        self::assertMatchesRegularExpression('/^RUN nginx -t /m', $dockerfile, 'the configuration is checked while building');

        $digest = substr($from[1][0], (int) strpos($from[1][0], '@sha256:') + 8);
        foreach (['Dockerfile', 'mailserver/Dockerfile', 'docker-compose.yml', 'compose.local.yml'] as $other) {
            self::assertStringNotContainsString($digest, self::read($other), "the nginx digest lives only in webmail/Dockerfile, not in $other");
        }
        self::assertStringContainsString('`nginx:1.30-alpine` | BSD-2-Clause', self::read('THIRD-PARTY-LICENSES.md'));
    }

    public function testNginxServesTheHeadersEverywhereAndCachesOnlyHashedFiles(): void
    {
        $conf = self::read('webmail/nginx.conf');
        self::assertSame(1, preg_match_all('/^\s*listen\s/m', $conf), 'one listener');
        self::assertMatchesRegularExpression('/^\s*listen 8080 default_server;$/m', $conf);
        self::assertMatchesRegularExpression('/^pid \/tmp\/nginx\.pid;$/m', $conf, 'a read-only root: the pid file on the tmpfs');
        self::assertMatchesRegularExpression('/server_tokens off;/', $conf);
        self::assertMatchesRegularExpression('/if \(\$request_method !~ \^\(GET\|HEAD\)\$\) \{\s*return 405;\s*\}/', $conf);

        $locations = self::locations($conf);
        self::assertSame(['= /healthz', '^~ /jmap/', '^~ /.well-known/', '^~ /dav/', '^~ /assets/', '= /index.html', '/'], array_keys($locations));
        foreach (['^~ /jmap/', '^~ /.well-known/', '^~ /dav/'] as $mkMail) {
            self::assertSame('return 404;', trim($locations[$mkMail]), "$mkMail belongs to mk-mail: 404 here, never the client's page");
        }
        foreach (['^~ /assets/', '= /index.html', '/'] as $served) {
            self::assertStringContainsString('include /etc/nginx/webmail/security-headers.conf;', $locations[$served], "$served carries the security headers");
        }
        self::assertStringContainsString('add_header Cache-Control $webmail_asset_cache always;', $locations['^~ /assets/']);
        self::assertStringContainsString('try_files $uri =404;', $locations['^~ /assets/'], 'a missing hashed file is a 404, never the entry page');
        self::assertMatchesRegularExpression('/200\s+"public, max-age=31536000, immutable";\s*304\s+"public, max-age=31536000, immutable";\s*default\s+"no-store";/', $conf, 'a year only for a file that is there');
        self::assertStringContainsString('add_header Cache-Control "no-cache" always;', $locations['= /index.html']);
        self::assertStringContainsString('add_header Cache-Control "no-cache" always;', $locations['/']);
        self::assertStringContainsString('try_files $uri /index.html;', $locations['/'], "the client's own routes get the entry page");
    }

    public function testTheContentSecurityPolicyAllowsNoInlineScriptAndNoOtherOrigin(): void
    {
        $headers = self::read('webmail/security-headers.conf');
        preg_match_all('/^add_header ([A-Za-z-]+) "([^"]*)"( always)?;$/m', $headers, $m, PREG_SET_ORDER);
        $set = [];
        foreach ($m as $line) {
            self::assertSame(' always', $line[3] ?? '', "{$line[1]} is sent on errors too");
            $set[$line[1]] = $line[2];
        }
        self::assertSame(['Content-Security-Policy', 'X-Content-Type-Options', 'X-Frame-Options', 'Referrer-Policy', 'Cross-Origin-Opener-Policy',
            'Cross-Origin-Resource-Policy', 'Permissions-Policy', 'Strict-Transport-Security'], array_keys($set));
        self::assertSame('nosniff', $set['X-Content-Type-Options']);
        self::assertSame('DENY', $set['X-Frame-Options']);
        self::assertSame('no-referrer', $set['Referrer-Policy']);

        $csp = [];
        foreach (explode(';', $set['Content-Security-Policy']) as $directive) {
            $parts = preg_split('/\s+/', trim($directive)) ?: [];
            $csp[array_shift($parts)] = $parts;
        }
        self::assertSame(["'none'"], $csp['default-src']);
        self::assertSame(["'self'"], $csp['script-src'], 'no inline script, no eval, no other host');
        self::assertSame(["'self'"], $csp['connect-src'], 'JMAP on this origin only');
        self::assertSame(["'none'"], $csp['frame-ancestors']);
        self::assertSame(["'none'"], $csp['base-uri']);
        self::assertSame(["'none'"], $csp['object-src']);
        self::assertSame(["'self'"], $csp['form-action']);
        self::assertSame(["'self'", 'blob:'], $csp['frame-src'], 'the message frame and blob previews');
        self::assertStringNotContainsString('unsafe-eval', $set['Content-Security-Policy']);
        self::assertStringNotContainsString('*', $set['Content-Security-Policy'], 'no wildcard host');
        self::assertArrayNotHasKey('script-src-elem', $csp);
        self::assertArrayNotHasKey('script-src-attr', $csp);
        self::assertStringContainsString($set['Content-Security-Policy'], self::read('docs/OPERATIONS.md'), 'the runbook quotes the policy as served');
    }

    public function testThePlaceholderHasNoInlineScriptAndItsHashedNamesAreItsHashes(): void
    {
        $html = self::read('webmail/placeholder/index.html');
        preg_match_all('/<script\b[^>]*>(.*?)<\/script>/is', $html, $scripts, PREG_SET_ORDER);
        self::assertCount(1, $scripts);
        self::assertMatchesRegularExpression('/\ssrc="\/assets\/[^"]+"/', $scripts[0][0]);
        self::assertSame('', trim($scripts[0][1]), 'the script tag is empty');
        self::assertDoesNotMatchRegularExpression('/\son[a-z]+\s*=/i', $html, 'no inline event handler');
        self::assertDoesNotMatchRegularExpression('/<style\b|\sstyle\s*=/i', $html, 'styles come from the stylesheet');
        self::assertDoesNotMatchRegularExpression('/javascript:/i', $html);

        preg_match_all('#(?:src|href)="/assets/([^"]+)"#', $html, $refs);
        $files = array_map('basename', glob(dirname(__DIR__, 2) . '/webmail/placeholder/assets/*') ?: []);
        sort($files);
        $named = $refs[1];
        sort($named);
        self::assertSame($files, $named, 'the page names every file under assets/ and nothing else');
        foreach ($files as $file) {
            self::assertSame(1, preg_match('/^placeholder-([0-9a-f]{8})\.(js|css)$/', $file, $m), "$file: a hashed name");
            self::assertSame($m[1], substr(hash('sha256', self::read("webmail/placeholder/assets/$file")), 0, 8),
                "$file: the name is the first 8 hex characters of its SHA-256 (rename it after a change, or the year-long cache serves the old one)");
        }

        $js = self::read('webmail/placeholder/assets/' . (string) current(array_filter($files, static fn (string $f): bool => str_ends_with($f, '.js'))));
        foreach (['innerHTML', 'outerHTML', 'insertAdjacentHTML', 'document.write', 'eval(', 'new Function', 'localStorage', 'sessionStorage'] as $sink) {
            self::assertStringNotContainsString($sink, $js, "the placeholder never uses $sink");
        }
        self::assertStringContainsString("'/jmap/auth/login'", $js);
        self::assertStringContainsString("'X-Mailkern-CSRF'", $js, 'sign-out sends the CSRF header');
    }

    public function testTheRunbookAndTheLocalMailHostRouteTheSamePathsWithTheRestToTheClient(): void
    {
        $doc = self::read('docs/OPERATIONS.md');
        self::assertSame(1, preg_match('/## Serve the web client\n(.*?)\n## /s', $doc, $section));
        self::assertSame(1, preg_match('/```nginx\n(.*?)```/s', $section[1], $block), 'the section has the proxy block');
        $documented = self::proxied($block[1]);
        $local = self::proxied(self::read('webmail/local-mail-host.conf'));
        self::assertSame(array_keys($documented), array_keys($local), 'the same locations, in the same order');
        self::assertSame('http://127.0.0.1:18080', $documented['/'], 'the runbook: / to WEBMAIL_PUBLISH');
        self::assertSame('http://webmail-live:8080', $local['/'], 'locally: / to webmail-live');
        foreach (['= /.well-known/jmap', '/jmap/'] as $jmap) {
            self::assertSame('http://127.0.0.1:18443', $documented[$jmap]);
            self::assertSame('http://mk-mail-live:8443', $local[$jmap]);
        }
        foreach ([$block[1], self::read('webmail/local-mail-host.conf')] as $conf) {
            self::assertStringContainsString('proxy_set_header X-Forwarded-Proto https;', $conf);
            self::assertStringNotContainsString('add_header', $conf, 'the headers come from webmail; the proxy adds and strips none');
        }

        $local = self::service('compose.local.yml', 'mail-host-live');
        self::assertSame(['127.0.0.1:${MK_LIVE_HTTPS_PORT:-8443}:8443'], $local['ports']);
        self::assertSame('https://localhost:${MK_LIVE_HTTPS_PORT:-8443}', self::service('compose.local.yml', 'mk-mail-live')['environment']['MK_MAIL_JMAP_URL'],
            'mk-mail-live knows the local mail host\'s origin, or the sign-in is refused');
        foreach (['webmail-live', 'mail-host-live'] as $name) {
            $service = self::service('compose.local.yml', $name);
            self::assertSame(['mailserver'], $service['profiles']);
            self::assertTrue($service['read_only']);
            self::assertSame(['ALL'], $service['cap_drop']);
        }
        self::assertArrayNotHasKey('ports', self::service('compose.local.yml', 'webmail-live'), 'reached through the local mail host only');
    }

    /** @return array<string, mixed> */
    private static function service(string $file, string $name): array
    {
        $compose = (array) Yaml::parseFile(dirname(__DIR__, 2) . '/' . $file);
        self::assertArrayHasKey($name, $compose['services'], "$file has $name");
        return (array) $compose['services'][$name];
    }

    /** @return array<string, string> location => its body (braces matched), for the file's last server block */
    private static function locations(string $conf): array
    {
        $server = (string) preg_replace('/#[^\n]*/', '', substr($conf, (int) strrpos($conf, 'server {')));
        preg_match_all('/\blocation\s+([^{]+?)\s*\{/', $server, $m, PREG_OFFSET_CAPTURE | PREG_SET_ORDER);
        $out = [];
        foreach ($m as $hit) {
            $start = $hit[0][1] + strlen($hit[0][0]);
            $depth = 1;
            for ($i = $start; $i < strlen($server) && $depth > 0; $i++) {
                $depth += $server[$i] === '{' ? 1 : ($server[$i] === '}' ? -1 : 0);
            }
            $out[trim($hit[1][0])] = substr($server, $start, $i - $start - 1);
        }
        return $out;
    }

    /** @return array<string, string> location => proxy_pass target, for the last server block of a proxy */
    private static function proxied(string $conf): array
    {
        preg_match_all('/location ([^{]+?)\s*\{[^}]*?proxy_pass ([^;]+);/s', substr($conf, (int) strrpos($conf, 'server {')), $m, PREG_SET_ORDER);
        $out = [];
        foreach ($m as $hit) {
            $out[trim($hit[1])] = trim($hit[2]);
        }
        return $out;
    }

    /** @param array<string, string> $settings */
    private static function interpolate(string $entry, array $settings): string
    {
        return (string) preg_replace_callback('/\$\{([A-Z0-9_]+):-([^}]*)\}/', static fn (array $m): string => ($settings[$m[1]] ?? '') !== '' ? $settings[$m[1]] : $m[2], $entry);
    }

    private static function read(string $file): string
    {
        $text = @file_get_contents(dirname(__DIR__, 2) . '/' . $file);
        self::assertIsString($text, "$file is missing");
        return str_replace("\r\n", "\n", $text);
    }
}
