<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\MailServer\Linked\GoogleOAuth;
use Mailkern\MailServer\Linked\GoogleOAuthHttp;

/**
 * A fake of Google's OAuth 2.0 server (#1036), on both of its sides, as Google's documents describe them:
 *
 * - consent() plays the person at Google's sign-in page. It reads the authorization address Mailkern made and checks
 *   it as Google does:
 *   - the client is known
 *   - the redirect address is exactly one of the client's
 *   - response_type=code, access_type=offline, PKCE with S256
 *   It answers what Google adds to the redirect: the state and a code, or error=access_denied.
 * - post() is the token endpoint:
 *   - authorization_code: each code is taken once, with the client's secret, the same redirect address and the
 *     verifier of the challenge.
 *   - refresh_token: with the client's secret.
 *   It answers invalid_grant, invalid_client or redirect_uri_mismatch as Google would.
 *
 * Every token and code is made at random per test, so none is in a fixture. The fake keeps the forms it was sent, so a
 * test can see what reached "Google".
 */
final class FakeGoogleOAuthServer implements GoogleOAuthHttp
{
    /** @var array<string, array{secret: string, redirects: list<string>}> client id => its secret and redirect addresses */
    public array $clients = [];

    /** @var array<string, array{client: string, redirect: string, challenge: string, scope: string, used: bool}> */
    private array $codes = [];

    /** @var array<string, array{client: string, scope: string}> live refresh tokens */
    public array $refreshTokens = [];

    /** @var list<string> access tokens handed out, newest last */
    public array $accessTokens = [];

    /** @var list<array<string, string>> the forms posted to the token endpoint */
    public array $posted = [];

    /** The token endpoint cannot be reached (a \RuntimeException), or answers 503. */
    public bool $down = false;
    public bool $busy = false;

    /** The access tokens' lifetime, in seconds. */
    public int $expiresIn = 3599;

    /** The scope the last authorization address asked for, as Google's consent screen shows it (#1418). */
    public string $lastScopeAsked = '';

    /** Whether the code exchange answers a refresh token (Google does with access_type=offline and a consent). */
    public bool $giveRefreshToken = true;

    public function addClient(string $id, string $secret, string $redirect): void
    {
        $this->clients[$id] = ['secret' => $secret, 'redirects' => [$redirect]];
    }

    /**
     * The person at Google's page: answers the redirect's query (state and code, or state and error), or throws when
     * Google would show its own error page instead of redirecting (a wrong client, a redirect address not registered).
     *
     * @param bool $grantMail false when the person unticks Gmail's scope on the granular consent screen
     * @param bool $grantCalendar false when the person unticks the calendar's scopes there (#1418)
     * @return array{state: string, code?: string, error?: string, scope?: string}
     */
    public function consent(string $url, bool $allow = true, bool $grantMail = true, bool $grantCalendar = true): array
    {
        $parts = parse_url($url);
        if (($parts['scheme'] ?? '') . '://' . ($parts['host'] ?? '') . ($parts['path'] ?? '') !== GoogleOAuth::AUTH_URL) {
            throw new \RuntimeException('Not Google\'s authorization address.');
        }
        parse_str($parts['query'] ?? '', $q);
        $client = $this->clients[(string) ($q['client_id'] ?? '')] ?? throw new \RuntimeException('Google: invalid_client (OAuth client was not found).');
        $redirect = (string) ($q['redirect_uri'] ?? '');
        if (!in_array($redirect, $client['redirects'], true)) {
            throw new \RuntimeException('Google: redirect_uri_mismatch.');
        }
        foreach (['response_type' => 'code', 'access_type' => 'offline', 'code_challenge_method' => 'S256', 'prompt' => 'consent'] as $name => $want) {
            if (($q[$name] ?? null) !== $want) {
                throw new \RuntimeException("Google: $name is not $want.");
            }
        }
        $state = (string) ($q['state'] ?? '');
        if (!$allow) {
            return ['state' => $state, 'error' => 'access_denied'];
        }
        $scope = $grantMail ? (string) $q['scope'] : 'openid';
        if (!$grantCalendar) {
            $scope = implode(' ', array_diff(explode(' ', $scope), GoogleOAuth::CALENDAR_SCOPES));
        }
        $this->lastScopeAsked = (string) ($q['scope'] ?? '');
        $code = '4/0' . bin2hex(random_bytes(24));
        $this->codes[$code] = ['client' => (string) $q['client_id'], 'redirect' => $redirect, 'challenge' => (string) ($q['code_challenge'] ?? ''), 'scope' => $scope, 'used' => false];
        return ['state' => $state, 'code' => $code, 'scope' => $scope];
    }

    /** The person removes Mailkern's access in their Google account: every refresh token of the client stops working. */
    public function revoke(string $clientId): void
    {
        foreach ($this->refreshTokens as $token => $grant) {
            if ($grant['client'] === $clientId) {
                unset($this->refreshTokens[$token]);
            }
        }
    }

    public function post(string $url, #[\SensitiveParameter] array $form): array
    {
        if ($this->down) {
            throw new \RuntimeException('The fake token endpoint is down.');
        }
        if ($url !== GoogleOAuth::TOKEN_URL) {
            throw new \RuntimeException('Not Google\'s token address.');
        }
        $this->posted[] = $form;
        if ($this->busy) {
            return ['status' => 503, 'body' => ['error' => 'temporarily_unavailable']];
        }
        $client = $this->clients[$form['client_id'] ?? ''] ?? null;
        if ($client === null || !hash_equals($client['secret'], $form['client_secret'] ?? '')) {
            return ['status' => 401, 'body' => ['error' => 'invalid_client', 'error_description' => 'The OAuth client was not found.']];
        }
        return match ($form['grant_type'] ?? '') {
            'authorization_code' => $this->exchange($form),
            'refresh_token' => $this->refresh($form),
            default => ['status' => 400, 'body' => ['error' => 'unsupported_grant_type']],
        };
    }

    /** @param array<string, string> $form @return array{status: int, body: array<string, mixed>} */
    private function exchange(array $form): array
    {
        $code = $this->codes[$form['code'] ?? ''] ?? null;
        if ($code === null || $code['used'] || $code['client'] !== $form['client_id']) {
            return ['status' => 400, 'body' => ['error' => 'invalid_grant', 'error_description' => 'Bad Request']];
        }
        $this->codes[$form['code']]['used'] = true;
        if (($form['redirect_uri'] ?? '') !== $code['redirect']) {
            return ['status' => 400, 'body' => ['error' => 'redirect_uri_mismatch', 'error_description' => 'Bad Request']];
        }
        $verifier = $form['code_verifier'] ?? '';
        if (rtrim(strtr(base64_encode(hash('sha256', $verifier, true)), '+/', '-_'), '=') !== $code['challenge']) {
            return ['status' => 400, 'body' => ['error' => 'invalid_grant', 'error_description' => 'Missing code verifier.']];
        }
        $body = ['access_token' => $this->newAccessToken(), 'expires_in' => $this->expiresIn, 'scope' => $code['scope'], 'token_type' => 'Bearer'];
        if ($this->giveRefreshToken) {
            $refresh = '1//0' . bin2hex(random_bytes(24));
            $this->refreshTokens[$refresh] = ['client' => $code['client'], 'scope' => $code['scope']];
            $body['refresh_token'] = $refresh;
        }
        return ['status' => 200, 'body' => $body];
    }

    /** @param array<string, string> $form @return array{status: int, body: array<string, mixed>} */
    private function refresh(array $form): array
    {
        $grant = $this->refreshTokens[$form['refresh_token'] ?? ''] ?? null;
        if ($grant === null || $grant['client'] !== $form['client_id']) {
            return ['status' => 400, 'body' => ['error' => 'invalid_grant', 'error_description' => 'Token has been expired or revoked.']];
        }
        return ['status' => 200, 'body' => ['access_token' => $this->newAccessToken(), 'expires_in' => $this->expiresIn, 'scope' => $grant['scope'], 'token_type' => 'Bearer']];
    }

    private function newAccessToken(): string
    {
        return $this->accessTokens[] = 'ya29.' . bin2hex(random_bytes(32));
    }
}
