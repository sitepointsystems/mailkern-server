<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Shared\Crypto\Encryptor;
use Mailkern\Tenancy\Actor;

/**
 * The OAuth tokens of the linked accounts that sign in with Google (work item #1036). It holds the calls to Google's
 * token endpoint and the sealing of what they hand out:
 * - the refresh token, in password_sealed with the purpose refresh_token
 * - the client secret, in oauth_secret_sealed
 * - the last access token, in oauth_access_sealed, with oauth_access_expires_at
 * Each is sealed with the account's id and its purpose (Encryptor), and none is in an answer, a log line, the audit
 * or an exception's message.
 *
 * accessToken() is how anything logs in to the account's IMAP or SMTP server: the connection test and the pull
 * (LinkedAccountPull) now, and the sending (L3) later. It answers the kept access token while it has more than a minute left, and
 * otherwise gets a new one with the refresh token. When Google does not take the refresh token any more (invalid_grant:
 * revoked, unused for six months, the Google password changed, an app left in Testing) or does not take the client
 * (deleted, the secret changed), the account is paused with state_reason sign_in_again. The refresh token and the
 * access token are dropped, and mailbox.linked_account_sign_in_needed goes in the audit. The account never just stops:
 * it waits until the person signs in again. When Google cannot be reached, nothing changes and the caller tries again
 * later.
 */
final class LinkedAccountTokens
{
    public const string REFRESH = 'refresh_token';
    public const string SECRET = 'client_secret';
    public const string ACCESS = 'access_token';
    /** An access token with less than this left is not used: a login takes a while. */
    private const int MARGIN_SECONDS = 60;
    /** The longest an access token is kept, whatever Google says (Google's last about an hour). */
    private const int MAX_LIFETIME_SECONDS = 3600;

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly LinkedAccountRepository $accounts,
        private readonly Encryptor $encryptor,
        private readonly AuditLog $audit,
        private readonly GoogleOAuthHttp $http,
    ) {
    }

    /**
     * Exchange a sign-in's code for its tokens (the code flow's last step). Answers the tokens, or the reason it did
     * not work: GoogleOAuth::CLIENT_REFUSED, GoogleOAuth::GRANT_REFUSED (the code), scope_not_granted (Gmail was
     * unticked on Google's screen), no_refresh_token, or google_unavailable. scope is what Google said it granted, as
     * it is kept (#1418: whether the calendar's scopes are in it).
     *
     * @return array{access: string, expires_in: int, refresh: string, scope: string}|string
     */
    public function exchange(string $clientId, #[\SensitiveParameter] string $secret, #[\SensitiveParameter] string $code, #[\SensitiveParameter] string $verifier, string $redirectUri): array|string
    {
        try {
            $answer = $this->http->post(GoogleOAuth::TOKEN_URL, [
                'grant_type' => 'authorization_code',
                'code' => $code,
                'client_id' => $clientId,
                'client_secret' => $secret,
                'redirect_uri' => $redirectUri,
                'code_verifier' => $verifier,
            ]);
        } catch (\RuntimeException) {
            return 'google_unavailable';
        }
        if ($answer['status'] !== 200) {
            return GoogleOAuth::refusal($answer) ?? 'google_unavailable';
        }
        $body = $answer['body'];
        if (!GoogleOAuth::validToken($body['access_token'] ?? null, GoogleOAuth::MAX_ACCESS_TOKEN)) {
            return 'google_unavailable';
        }
        if (!GoogleOAuth::grantsMail($body['scope'] ?? null)) {
            return 'scope_not_granted';
        }
        if (!GoogleOAuth::validToken($body['refresh_token'] ?? null, GoogleOAuth::MAX_REFRESH_TOKEN)) {
            return 'no_refresh_token';
        }
        /** @var string $access */
        $access = $body['access_token'];
        /** @var string $refresh */
        $refresh = $body['refresh_token'];
        return ['access' => $access, 'expires_in' => self::lifetime($body['expires_in'] ?? null), 'refresh' => $refresh, 'scope' => LinkedAccountCalendar::scopeText($body['scope'] ?? null)];
    }

    /**
     * An access token for the account's IMAP and SMTP logins. For an account that does not sign in with Google, a
     * \LogicException. 409 sign_in_again when the account waits for the person to sign in again, or Google has just
     * refused its sign-in. 503 google_unavailable when Google cannot be reached now (nothing changes then).
     */
    public function accessToken(LinkedAccount $account): string
    {
        if (!$account->isOAuth()) {
            throw new \LogicException('Only an account that signs in with Google has an access token.');
        }
        if ($account->stateReason === LinkedAccount::SIGN_IN_AGAIN) {
            throw self::signInAgain();
        }
        $sealed = $this->accounts->sealedOAuth($account->id);
        $now = $this->clock->now();
        if ($sealed['access'] !== null && $sealed['access_expires_at'] !== null
            && new \DateTimeImmutable($sealed['access_expires_at'], new \DateTimeZone('UTC')) > $now->modify('+' . self::MARGIN_SECONDS . ' seconds')) {
            $access = $this->open($account, self::ACCESS, $sealed['access']);
            if ($access !== null) {
                return $access;
            }
        }
        $sealedRefresh = $this->accounts->sealedPassword($account->id);
        $refresh = $this->open($account, self::REFRESH, $sealedRefresh);
        $secret = $this->open($account, self::SECRET, $sealed['secret']);
        if ($refresh === null || $secret === null || $account->oauthClientId === null) {
            $this->needsSignIn($account, 'no_token');
            throw self::signInAgain();
        }
        try {
            $answer = $this->http->post(GoogleOAuth::TOKEN_URL, [
                'grant_type' => 'refresh_token',
                'refresh_token' => $refresh,
                'client_id' => $account->oauthClientId,
                'client_secret' => $secret,
            ]);
        } catch (\RuntimeException) {
            throw self::unavailable();
        }
        if ($answer['status'] !== 200) {
            $refusal = GoogleOAuth::refusal($answer);
            if ($refusal === null) {
                throw self::unavailable();
            }
            $this->needsSignIn($account, $refusal);
            throw self::signInAgain();
        }
        $access = $answer['body']['access_token'] ?? null;
        if (!GoogleOAuth::validToken($access, GoogleOAuth::MAX_ACCESS_TOKEN)) {
            throw self::unavailable();
        }
        /** @var string $access */
        $this->keep($account, $access, self::lifetime($answer['body']['expires_in'] ?? null));
        // Google may hand out a new refresh token with a refresh; the old one then stops working.
        $newRefresh = $answer['body']['refresh_token'] ?? null;
        if (GoogleOAuth::validToken($newRefresh, GoogleOAuth::MAX_REFRESH_TOKEN) && $newRefresh !== $refresh) {
            /** @var string $newRefresh */
            // only over the one just used: a sign-in that came meanwhile brought a newer one
            $this->db->execute('UPDATE linked_accounts SET password_sealed = ?, password_sealed_at = ? WHERE id = ? AND password_sealed = ?', [$this->seal($account->publicId, self::REFRESH, $newRefresh), $this->db->now(), $account->id, $sealedRefresh]);
        }
        return $access;
    }

    /**
     * The mail server refused the access token it was given. The kept one is dropped, and Google is asked for another
     * with the refresh token, which tells a sign-in that has ended (the account then waits in sign_in_again) from a
     * login refused for another reason (the new token is kept for the next login). Google out of reach changes nothing.
     */
    public function refused(LinkedAccount $account): void
    {
        $this->accounts->dropAccessToken($account->id);
        try {
            $this->accessToken($account);
        } catch (Failure) {
            // sign_in_again is on the account now; google_unavailable is found out at the next login
        }
    }

    /** Keep an access token, sealed, for its lifetime in seconds. */
    public function keep(LinkedAccount $account, #[\SensitiveParameter] string $access, int $lifetime): void
    {
        $this->accounts->keepAccessToken($account->id, $this->seal($account->publicId, self::ACCESS, $access), $this->db->format($this->clock->now()->modify("+$lifetime seconds")));
    }

    /** A value sealed for the account $publicId and the purpose. */
    public function seal(string $publicId, string $purpose, #[\SensitiveParameter] string $value): string
    {
        return $this->encryptor->encrypt($value, LinkedAccountService::context($publicId, $purpose));
    }

    /** The account's client secret, opened, or null (none kept, or it does not open). */
    public function clientSecret(LinkedAccount $account): ?string
    {
        return $this->open($account, self::SECRET, $this->accounts->sealedOAuth($account->id)['secret']);
    }

    /**
     * Google no longer takes the account's sign-in. The account is paused (sign_in_again), its refresh token and access
     * token go, the client and its secret stay for the next sign-in, and the audit says why: grant_refused,
     * client_refused or no_token. The actor is the system: no person did it.
     */
    private function needsSignIn(LinkedAccount $account, string $why): void
    {
        $this->db->transaction(function () use ($account, $why): void {
            $current = $this->accounts->lock($account->id);
            if ($current === null || $current->stateReason === LinkedAccount::SIGN_IN_AGAIN || $current->version !== $account->version) {
                return; // gone, waiting already, or changed while Google was asked (the person signed in again): that stands
            }
            $this->accounts->update($current->id, $current->version, [
                'state' => LinkedAccount::PAUSED, 'state_reason' => LinkedAccount::SIGN_IN_AGAIN,
                'password_sealed' => null, 'password_sealed_at' => null, 'oauth_access_sealed' => null, 'oauth_access_expires_at' => null,
            ]) || throw new \LogicException('The linked account changed under its lock.');
            $this->audit->record(Actor::system(), $current->tenantId, 'mailbox.linked_account_sign_in_needed', 'mailbox', $current->mailboxPublicId, [
                'linked_account' => $current->publicId, 'address' => $current->address, 'reason' => $why, 'was' => $current->state,
            ]);
        });
    }

    private function open(LinkedAccount $account, string $purpose, ?string $sealed): ?string
    {
        if ($sealed === null || $sealed === '') {
            return null;
        }
        try {
            return $this->encryptor->decrypt($sealed, LinkedAccountService::context($account->publicId, $purpose));
        } catch (CryptoException) {
            return null;
        }
    }

    /** Google's expires_in, in seconds: 60 to an hour; anything else is read as 10 minutes. */
    private static function lifetime(mixed $expiresIn): int
    {
        return is_int($expiresIn) && $expiresIn >= 60 ? min($expiresIn, self::MAX_LIFETIME_SECONDS) : 600;
    }

    public static function signInAgain(): Failure
    {
        return Failure::conflict(LinkedAccount::SIGN_IN_AGAIN, 'Google no longer takes this account\'s sign-in (access was removed, the Google password changed, or the app\'s sign-ins end after 7 days in Testing). Sign in with Google again.');
    }

    private static function unavailable(): Failure
    {
        return Failure::unavailable('google_unavailable', 'Google could not be reached to sign in to the account. Try again in a minute.');
    }
}
