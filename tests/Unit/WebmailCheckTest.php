<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\MailServer\Webmail\WebmailCheck;
use PHPUnit\Framework\TestCase;

/**
 * bin/webmail-check's verdicts (work item #688) on recorded answers: a mail host served as the runbook says passes,
 * directly and through the proxy; each misrouting and each missing header or cache rule fails its own check.
 */
final class WebmailCheckTest extends TestCase
{
    private const string BASE = 'https://mail.example.com';
    private const string CSP = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https:; font-src 'self'; connect-src 'self'; media-src 'self' blob:; frame-src 'self' blob:; worker-src 'self'; manifest-src 'self'; form-action 'self'; base-uri 'none'; object-src 'none'; frame-ancestors 'none'";
    private const string PAGE = '<!doctype html><link rel="stylesheet" href="/assets/index-1a2b3c4d.css"><script type="module" src="/assets/index-5e6f7a8b.js"></script>';

    /** @return array<string, array{status: int, headers: array<string, string>, body: string}> "METHOD path" => answer */
    private static function servedAsTheRunbookSays(): array
    {
        $headers = ['content-security-policy' => self::CSP, 'x-content-type-options' => 'nosniff', 'referrer-policy' => 'no-referrer', 'x-frame-options' => 'DENY'];
        $page = ['status' => 200, 'headers' => $headers + ['content-type' => 'text/html; charset=utf-8', 'cache-control' => 'no-cache'], 'body' => self::PAGE];
        return [
            'GET /' => $page,
            'GET /webmail-check/a/client/route' => $page,
            'GET /assets/index-1a2b3c4d.css' => ['status' => 200, 'headers' => $headers + ['content-type' => 'text/css', 'cache-control' => WebmailCheck::IMMUTABLE], 'body' => 'body{}'],
            'GET /assets/webmail-check-missing-00000000.js' => ['status' => 404, 'headers' => $headers + ['cache-control' => 'no-store'], 'body' => 'Not Found'],
            'POST /' => ['status' => 405, 'headers' => [], 'body' => ''],
            'GET /.well-known/jmap' => ['status' => 401, 'headers' => ['www-authenticate' => 'Basic realm="mail"'], 'body' => ''],
            'GET /jmap/auth/session' => ['status' => 401, 'headers' => ['content-type' => 'application/problem+json'], 'body' => '{"status":401}'],
            'GET /healthz' => ['status' => 200, 'headers' => [], 'body' => "ok\n"],
        ];
    }

    /**
     * @param array<string, array{status: int, headers: array<string, string>, body: string}> $answers
     * @return array<string, string> check => status
     */
    private static function verdicts(array $answers, bool $direct = false): array
    {
        $check = new WebmailCheck(static function (string $method, string $url) use ($answers): ?array {
            self::assertStringStartsWith(self::BASE . '/', $url, 'every request goes to the given base');
            return $answers[$method . ' ' . substr($url, strlen(self::BASE))] ?? null;
        });
        $verdicts = [];
        foreach ($check->run(self::BASE . '/', $direct) as $result) {
            $verdicts[$result['check']] = $result['status'];
        }
        return $verdicts;
    }

    /** @param array<string, string> $verdicts @return list<string> */
    private static function failed(array $verdicts): array
    {
        return array_keys(array_filter($verdicts, static fn (string $s): bool => $s === WebmailCheck::FAIL));
    }

    public function testTheMailHostAsTheRunbookSaysPasses(): void
    {
        $verdicts = self::verdicts(self::servedAsTheRunbookSays());
        self::assertSame([], self::failed($verdicts));
        self::assertArrayHasKey('/.well-known/jmap reaches mk-mail', $verdicts);
        self::assertArrayHasKey('browser sign-in on the same origin', $verdicts);
        self::assertArrayNotHasKey('health check', $verdicts, 'not on the mail host');
    }

    public function testTheContainerItselfPassesWithItsOwn404sForJmap(): void
    {
        $answers = self::servedAsTheRunbookSays();
        $answers['GET /.well-known/jmap'] = ['status' => 404, 'headers' => [], 'body' => ''];
        $answers['GET /jmap/auth/session'] = ['status' => 404, 'headers' => ['content-type' => 'text/html'], 'body' => ''];
        $verdicts = self::verdicts($answers, true);
        self::assertSame([], self::failed($verdicts));
        self::assertSame(WebmailCheck::OK, $verdicts['health check']);
        self::assertSame(WebmailCheck::OK, $verdicts["JMAP paths are not the client's"]);
    }

    public function testAProxyThatSendsJmapToTheWebmailFails(): void
    {
        $answers = self::servedAsTheRunbookSays();
        $answers['GET /.well-known/jmap'] = ['status' => 404, 'headers' => [], 'body' => ''];
        $answers['GET /jmap/auth/session'] = ['status' => 404, 'headers' => ['content-type' => 'text/html'], 'body' => ''];
        self::assertSame(['/.well-known/jmap reaches mk-mail', 'browser sign-in on the same origin'], self::failed(self::verdicts($answers)));
    }

    public function testMkMailWithoutTheControlPlaneFailsTheSignIn(): void
    {
        $answers = self::servedAsTheRunbookSays();
        $answers['GET /jmap/auth/session'] = ['status' => 404, 'headers' => ['content-type' => 'application/problem+json'], 'body' => ''];
        self::assertSame(['browser sign-in on the same origin'], self::failed(self::verdicts($answers)));
    }

    public function testAMissingFileServedAsTheEntryPageFails(): void
    {
        $answers = self::servedAsTheRunbookSays();
        $answers['GET /assets/webmail-check-missing-00000000.js'] = $answers['GET /'];
        self::assertSame(['missing file is a 404 not cached'], self::failed(self::verdicts($answers)));
    }

    public function testAHashedFileWithoutTheYearLongCacheFails(): void
    {
        $answers = self::servedAsTheRunbookSays();
        $answers['GET /assets/index-1a2b3c4d.css']['headers']['cache-control'] = 'no-cache';
        self::assertSame(['hashed file cached for a year'], self::failed(self::verdicts($answers)));
    }

    public function testAnEntryPageCachedLikeAFileFails(): void
    {
        $answers = self::servedAsTheRunbookSays();
        $answers['GET /']['headers']['cache-control'] = 'public, max-age=3600';
        self::assertContains('entry page is asked again', self::failed(self::verdicts($answers)));
    }

    public function testAnInlineScriptFails(): void
    {
        $answers = self::servedAsTheRunbookSays();
        $answers['GET /']['body'] = self::PAGE . '<script>window.config = {};</script>';
        $answers['GET /webmail-check/a/client/route']['body'] = $answers['GET /']['body'];
        self::assertSame(['no inline script'], self::failed(self::verdicts($answers)));
    }

    public function testAWeakerPolicyAndAMissingHeaderFail(): void
    {
        $answers = self::servedAsTheRunbookSays();
        $answers['GET /']['headers']['content-security-policy'] = "default-src 'self'; script-src 'self' 'unsafe-inline'";
        unset($answers['GET /']['headers']['referrer-policy']);
        self::assertSame(['entry page: content security policy', 'entry page: security headers'], self::failed(self::verdicts($answers)));
    }

    public function testAProxyThatStripsTheHeadersFailsOnEveryFile(): void
    {
        $answers = self::servedAsTheRunbookSays();
        foreach (['GET /', 'GET /assets/index-1a2b3c4d.css'] as $key) {
            $answers[$key]['headers'] = array_intersect_key($answers[$key]['headers'], ['content-type' => 1, 'cache-control' => 1]);
        }
        self::assertSame(['entry page: content security policy', 'entry page: security headers', 'hashed file: content security policy', 'hashed file: security headers'],
            self::failed(self::verdicts($answers)));
    }

    public function testPostAcceptedAndAClientRouteThatIs404Fail(): void
    {
        $answers = self::servedAsTheRunbookSays();
        $answers['POST /'] = $answers['GET /'];
        $answers['GET /webmail-check/a/client/route'] = ['status' => 404, 'headers' => [], 'body' => ''];
        self::assertSame(['client route gets the entry page', 'only GET and HEAD'], self::failed(self::verdicts($answers)));
    }

    public function testNoAnswerAtAllIsOneFailure(): void
    {
        $verdicts = self::verdicts([]);
        self::assertSame(['entry page' => WebmailCheck::FAIL], $verdicts);
    }
}
