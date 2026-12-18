<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

/**
 * Google's side of a linked Gmail account that signs in with OAuth (work item #1036, slice L6). The person's own
 * OAuth client, made in their own Google Cloud project, is used. Mailkern has no Google app of its own. Everything
 * here follows Google's own documents, as read for the finding (docs/LINKED-ACCOUNTS-GOOGLE.md):
 *
 * - The scope for IMAP and SMTP is https://mail.google.com/ (Gmail's "OAuth 2.0 Mechanism", XOAUTH2).
 * - The authorization code flow for web server apps:
 *   - response_type=code
 *   - access_type=offline, without which no refresh token is returned
 *   - prompt=consent, because a refresh token comes only with a consent
 *   - state, against forgery
 *   - PKCE with S256
 * - The redirect is one fixed HTTPS path on the Mailkern host (CALLBACK_PATH). Google takes only an exact match.
 * - The token endpoint answers invalid_grant for a refresh token that no longer works: revoked, unused for six months,
 *   the Google password changed, or an External app left in Testing past its 7 days. The account then needs the
 *   person to sign in again.
 */
final class GoogleOAuth
{
    public const string AUTH_URL = 'https://accounts.google.com/o/oauth2/v2/auth';
    public const string TOKEN_URL = 'https://oauth2.googleapis.com/token';
    public const string SCOPE = 'https://mail.google.com/';
    /**
     * The scopes a sign-in adds when it brings the account's calendars too (#1418, decisions 1 and 4 of its plan): the
     * events of the calendars the person owns, and the list of their calendars, read only. They are the narrowest
     * that let a two-way mirror of one's own calendars work (the Calendar API's "Choose scopes" page). Calendars the
     * person only subscribes to are left out: those would need the wider calendar.events.
     */
    public const array CALENDAR_SCOPES = [
        'https://www.googleapis.com/auth/calendar.events.owned',
        'https://www.googleapis.com/auth/calendar.calendarlist.readonly',
    ];
    public const string CALLBACK_PATH = '/oauth/google/callback';
    public const string PROVIDER = 'google';
    /** The preset a Google account uses: Gmail's IMAP and SMTP servers. */
    public const string PRESET = 'gmail';

    /** Google's limits on what it hands out (OAuth 2.0 overview, "Token size"), with room. */
    public const int MAX_CODE = 1024;
    public const int MAX_ACCESS_TOKEN = 4096;
    public const int MAX_REFRESH_TOKEN = 1024;
    /** A client id is "<digits>-<letters>.apps.googleusercontent.com"; a secret is printable, with no spaces. */
    public const int MAX_CLIENT_ID = 256;
    public const int MAX_CLIENT_SECRET = 256;

    /** How a token call ends, besides tokens. */
    public const string GRANT_REFUSED = 'grant_refused';
    public const string CLIENT_REFUSED = 'client_refused';

    /**
     * The address the person sends Google to (step 1 of the code flow).
     *
     * @param string $state the random state, sent back with the code
     * @param string $challenge the PKCE code challenge (S256) of the sign-in's verifier
     * @param bool $calendar whether it asks for the calendar scopes too (#1418)
     */
    public static function authorizeUrl(string $clientId, string $redirectUri, string $state, string $challenge, string $address, bool $calendar = false): string
    {
        return self::AUTH_URL . '?' . http_build_query([
            'client_id' => $clientId,
            'redirect_uri' => $redirectUri,
            'response_type' => 'code',
            'scope' => implode(' ', self::scopes($calendar)),
            'access_type' => 'offline',
            'prompt' => 'consent',
            'state' => $state,
            'code_challenge' => $challenge,
            'code_challenge_method' => 'S256',
            'login_hint' => $address,
        ], '', '&', PHP_QUERY_RFC3986);
    }

    /** A new PKCE code verifier (RFC 7636: 43 to 128 of [A-Za-z0-9-._~]), 64 characters from 48 random bytes. */
    public static function verifier(): string
    {
        return self::base64url(random_bytes(48));
    }

    /** The S256 code challenge of a verifier. */
    public static function challenge(string $verifier): string
    {
        return self::base64url(hash('sha256', $verifier, true));
    }

    /** A new state value: 32 random bytes, URL-safe. Only its hash is stored. */
    public static function state(): string
    {
        return self::base64url(random_bytes(32));
    }

    public static function stateHash(string $state): string
    {
        return hash('sha256', 'mailkern google oauth state v1' . "\x00" . $state);
    }

    /** Whether a client id has the form Google gives them. */
    public static function validClientId(mixed $id): bool
    {
        return is_string($id) && strlen($id) <= self::MAX_CLIENT_ID
            && preg_match('/^[0-9]{3,40}-[a-z0-9]{8,64}\.apps\.googleusercontent\.com\z/', $id) === 1;
    }

    /** Whether a client secret could be one: printable ASCII with no spaces. Google decides whether it is right. */
    public static function validClientSecret(mixed $secret): bool
    {
        return is_string($secret) && $secret !== '' && strlen($secret) <= self::MAX_CLIENT_SECRET
            && preg_match('/^[\x21-\x7e]+\z/', $secret) === 1;
    }

    /** Whether a token is one that can go into an XOAUTH2 line or a sealed column: printable ASCII, no spaces. */
    public static function validToken(mixed $token, int $max): bool
    {
        return is_string($token) && $token !== '' && strlen($token) <= $max && preg_match('/^[\x21-\x7e]+\z/', $token) === 1;
    }

    /** @return list<string> the scopes a sign-in asks for: Gmail's, and with $calendar the calendar's (#1418) */
    public static function scopes(bool $calendar): array
    {
        return $calendar ? [self::SCOPE, ...self::CALENDAR_SCOPES] : [self::SCOPE];
    }

    /** Whether the scope Google says it granted covers IMAP and SMTP (the person may untick it). */
    public static function grantsMail(mixed $scope): bool
    {
        return in_array(self::SCOPE, self::granted($scope), true);
    }

    /** Whether the scopes granted ($scope as Google gives it, space separated) cover every calendar scope (#1418). */
    public static function grantsCalendar(mixed $scope): bool
    {
        return array_diff(self::CALENDAR_SCOPES, self::granted($scope)) === [];
    }

    /**
     * The scopes Google said it granted, as a list: each a printable token without spaces, at most 20 of them. An
     * answer that is not a string grants none.
     *
     * @return list<string>
     */
    public static function granted(mixed $scope): array
    {
        if (!is_string($scope)) {
            return [];
        }
        $out = [];
        foreach (preg_split('/\s+/', trim($scope)) ?: [] as $one) {
            if ($one !== '' && strlen($one) <= 256 && preg_match('/^[\x21-\x7e]+\z/', $one) === 1 && !in_array($one, $out, true)) {
                $out[] = $one;
            }
        }
        return array_slice($out, 0, 20);
    }

    /**
     * What a failed token call means: GRANT_REFUSED for invalid_grant (the code or the refresh token no longer works),
     * CLIENT_REFUSED for a client Google does not take (deleted, a wrong secret, not a web client), null for anything
     * else (Google busy or down: try again later).
     *
     * @param array{status: int, body: array<string, mixed>} $answer
     */
    public static function refusal(array $answer): ?string
    {
        $error = $answer['body']['error'] ?? null;
        if ($answer['status'] >= 500 || $answer['status'] === 429) {
            return null;
        }
        return match ($error) {
            'invalid_grant' => self::GRANT_REFUSED,
            'invalid_client', 'unauthorized_client', 'deleted_client', 'disabled_client', 'org_internal', 'client_user_mismatch' => self::CLIENT_REFUSED,
            // another error Google names; a 4xx without one is not Google's answer (a proxy, a filter): try later
            default => is_string($error) && $error !== '' && $answer['status'] >= 400 ? self::CLIENT_REFUSED : null,
        };
    }

    /**
     * The step-by-step guide for the add-account screen: how a person makes their own Google OAuth client for
     * Mailkern. It follows Google's help pages as read on 2026-12-13 (docs/LINKED-ACCOUNTS-GOOGLE.md). $redirectUri is
     * the address to register, exactly.
     *
     * calendar (#1418) is what the person does as well, in the same project, when the sign-in is to bring the
     * account's calendars: switch on Google's Calendar API and add its two scopes on the consent screen.
     *
     * @return array{steps: list<string>, workspace: list<string>, notes: list<string>, calendar: list<string>}
     */
    public static function guide(string $redirectUri): array
    {
        return [
            'steps' => [
                'Sign in to Google with the Gmail account you are linking. Then open Google Cloud\'s Personal mode page: https://console.cloud.google.com/auth/overview/personal',
                'Create a project when it asks. The name it suggests is fine.',
                "Under Application type, choose Web application. Under Authorized redirect URIs, add exactly this address: $redirectUri",
                'Accept the terms and choose Continue. Copy the Client ID and the Client secret. Google shows the secret only this once.',
                'Paste both here and choose Sign in with Google. On Google\'s screen, allow access to your Gmail: Mailkern needs it to read and send your mail over IMAP and SMTP.',
            ],
            'workspace' => [
                'For a work or school account (Google Workspace), make the app in your organisation\'s Google Cloud project instead. Set its audience to Internal (Google Auth Platform, Audience), and make a Web application client with the same redirect address.',
                'If your organisation restricts Gmail for apps, an admin must tick Trust internal apps (Admin console, Security, API controls).',
            ],
            'notes' => [
                'A Personal mode app works only for the Google account that made it, and Google shows no warning for it.',
                'Do not use an External app that is still in Testing: Google ends its sign-in after 7 days.',
                'Changing your Google password, or removing Mailkern\'s access in your Google account, ends the sign-in. The account then asks you to sign in again.',
            ],
            'calendar' => [
                'To bring your Google calendars too, enable the Google Calendar API in the same project: open https://console.cloud.google.com/apis/library/calendar-json.googleapis.com and choose Enable.',
                'Then add the calendar\'s two scopes on the consent screen (Google Auth Platform, Data access, Add or remove scopes): ' . implode(' and ', self::CALENDAR_SCOPES) . '.',
                'On Google\'s screen, leave the calendar ticked as well as Gmail. Mailkern then shows the calendars you own, not those you only subscribe to. Mail and calendar share the one sign-in, so signing in again brings both back.',
            ],
        ];
    }

    private static function base64url(string $bytes): string
    {
        return rtrim(strtr(base64_encode($bytes), '+/', '-_'), '=');
    }
}
