<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\MailServer\Linked\GoogleOAuth;
use Mailkern\MailServer\Linked\NoLiveGoogleOAuthHttp;
use PHPUnit\Framework\TestCase;

/**
 * Google's side of a linked account's sign-in (#1036): PKCE as RFC 7636 defines it, the authorization address as
 * Google's web server flow takes it, what the token endpoint's refusals mean, and the guide naming the redirect address.
 */
final class GoogleOAuthTest extends TestCase
{
    public function testPkceIsRfc7636s(): void
    {
        // RFC 7636, Appendix B
        self::assertSame('E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM', GoogleOAuth::challenge('dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk'));
        $v = GoogleOAuth::verifier();
        self::assertMatchesRegularExpression('/^[A-Za-z0-9._~-]{43,128}$/', $v);
        self::assertNotSame($v, GoogleOAuth::verifier());
        self::assertMatchesRegularExpression('/^[A-Za-z0-9_-]{43}$/', GoogleOAuth::state());
        self::assertNotSame(GoogleOAuth::stateHash('a'), GoogleOAuth::stateHash('b'));
        self::assertSame(64, strlen(GoogleOAuth::stateHash('a')));
    }

    public function testTheAuthorizationAddress(): void
    {
        $url = GoogleOAuth::authorizeUrl('1-abcdefgh.apps.googleusercontent.com', 'https://mail.example.com/oauth/google/callback', 'the-state', 'the-challenge', 'person@example.com');
        self::assertStringStartsWith('https://accounts.google.com/o/oauth2/v2/auth?', $url);
        parse_str((string) parse_url($url, PHP_URL_QUERY), $q);
        self::assertSame([
            'client_id' => '1-abcdefgh.apps.googleusercontent.com', 'redirect_uri' => 'https://mail.example.com/oauth/google/callback',
            'response_type' => 'code', 'scope' => 'https://mail.google.com/', 'access_type' => 'offline', 'prompt' => 'consent',
            'state' => 'the-state', 'code_challenge' => 'the-challenge', 'code_challenge_method' => 'S256', 'login_hint' => 'person@example.com',
        ], $q);

        // #1418: with the calendar, the one consent asks for Gmail's scope and the calendar's two
        $url = GoogleOAuth::authorizeUrl('1-abcdefgh.apps.googleusercontent.com', 'https://mail.example.com/oauth/google/callback', 'the-state', 'the-challenge', 'person@example.com', true);
        parse_str((string) parse_url($url, PHP_URL_QUERY), $q);
        self::assertSame('https://mail.google.com/ https://www.googleapis.com/auth/calendar.events.owned https://www.googleapis.com/auth/calendar.calendarlist.readonly', $q['scope']);
    }

    public function testWhatWasGranted(): void
    {
        $all = 'https://mail.google.com/ https://www.googleapis.com/auth/calendar.events.owned  https://www.googleapis.com/auth/calendar.calendarlist.readonly';
        self::assertTrue(GoogleOAuth::grantsCalendar($all));
        self::assertTrue(GoogleOAuth::grantsMail($all));
        self::assertFalse(GoogleOAuth::grantsCalendar('https://mail.google.com/ https://www.googleapis.com/auth/calendar.events.owned'), 'both calendar scopes, or none');
        self::assertFalse(GoogleOAuth::grantsCalendar(null));
        self::assertSame(['a', 'b'], GoogleOAuth::granted(" a  b a \x01c\t"), 'duplicates and tokens with control characters go');
        self::assertSame([], GoogleOAuth::granted(['https://mail.google.com/']));
    }

    public function testClientsAndTokens(): void
    {
        self::assertTrue(GoogleOAuth::validClientId('123456789012-abcdefghijklmnopqrstuvwxyz012345.apps.googleusercontent.com'));
        foreach (['', 'abc', '123-ABC.apps.googleusercontent.com', '123-abcdefgh.apps.googleusercontent.com.example.com', "123-abcdefgh.apps.googleusercontent.com\n", 123] as $bad) {
            self::assertFalse(GoogleOAuth::validClientId($bad), var_export($bad, true));
        }
        self::assertTrue(GoogleOAuth::validClientSecret('GOCSPX-abc_DEF-123'));
        foreach (['', 'has space', "line\nbreak", str_repeat('a', 257), null] as $bad) {
            self::assertFalse(GoogleOAuth::validClientSecret($bad));
        }
        self::assertTrue(GoogleOAuth::validToken('ya29.a0-b_c', GoogleOAuth::MAX_ACCESS_TOKEN));
        self::assertFalse(GoogleOAuth::validToken("ya29.\x01auth", GoogleOAuth::MAX_ACCESS_TOKEN));
        self::assertFalse(GoogleOAuth::validToken(str_repeat('a', 11), 10));
        self::assertTrue(GoogleOAuth::grantsMail('openid https://mail.google.com/'));
        self::assertFalse(GoogleOAuth::grantsMail('https://www.googleapis.com/auth/gmail.readonly'));
        self::assertFalse(GoogleOAuth::grantsMail(null));
    }

    public function testWhatARefusalMeans(): void
    {
        self::assertSame(GoogleOAuth::GRANT_REFUSED, GoogleOAuth::refusal(['status' => 400, 'body' => ['error' => 'invalid_grant']]));
        self::assertSame(GoogleOAuth::CLIENT_REFUSED, GoogleOAuth::refusal(['status' => 401, 'body' => ['error' => 'invalid_client']]));
        self::assertSame(GoogleOAuth::CLIENT_REFUSED, GoogleOAuth::refusal(['status' => 400, 'body' => ['error' => 'redirect_uri_mismatch']]));
        self::assertNull(GoogleOAuth::refusal(['status' => 503, 'body' => ['error' => 'invalid_grant']]), 'Google down is not a refusal');
        self::assertNull(GoogleOAuth::refusal(['status' => 429, 'body' => []]));
        self::assertNull(GoogleOAuth::refusal(['status' => 302, 'body' => []]));
        self::assertNull(GoogleOAuth::refusal(['status' => 403, 'body' => []]), 'A 4xx that names no error drops no sign-in');
    }

    public function testTheGuideNamesTheRedirectAddress(): void
    {
        $guide = GoogleOAuth::guide('https://mail.example.com/oauth/google/callback');
        self::assertSame(['steps', 'workspace', 'notes', 'calendar'], array_keys($guide));
        self::assertStringContainsString('https://mail.example.com/oauth/google/callback', implode(' ', $guide['steps']));
        self::assertStringContainsString('https://console.cloud.google.com/auth/overview/personal', implode(' ', $guide['steps']));
        // #1418: the calendar needs Google's Calendar API on in the project, and its two scopes on the consent screen
        $calendar = implode(' ', $guide['calendar']);
        self::assertStringContainsString('Google Calendar API', $calendar);
        foreach (GoogleOAuth::CALENDAR_SCOPES as $scope) {
            self::assertStringContainsString($scope, $calendar);
        }
        foreach ([...$guide['steps'], ...$guide['workspace'], ...$guide['notes'], ...$guide['calendar']] as $line) {
            self::assertLessThanOrEqual(1000, strlen($line));
        }
    }

    public function testNoLiveCallsInTheTestEnvironment(): void
    {
        $this->expectExceptionMessage(NoLiveGoogleOAuthHttp::MESSAGE);
        (new NoLiveGoogleOAuthHttp())->post(GoogleOAuth::TOKEN_URL, ['grant_type' => 'refresh_token']);
    }
}
