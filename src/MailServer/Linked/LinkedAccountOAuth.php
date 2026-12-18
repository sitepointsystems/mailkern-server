<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\MailServer\MailboxRecord;
use Mailkern\MailServer\MailDirectory;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Shared\Crypto\Encryptor;
use Mailkern\Shared\RateLimit\RateLimiter;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;

/**
 * Signing a linked Gmail account in with Google, through the person's own OAuth client (work item #1036, slice L6;
 * docs/LINKED-ACCOUNTS-GOOGLE.md). It is for the mailbox's own person, over the mailbox's JMAP session
 * (LinkedAccount/signIn, /signInStatus). The steps:
 *
 * 1. start() takes the account to make (the address, and optionally the display name and how far back) or the
 *    account to sign in again, plus the OAuth client's id and secret. It keeps a sign-in for 10 minutes:
 *    - the hash of a random state
 *    - a PKCE verifier, sealed
 *    - the secret, sealed
 *    It answers the Google address to open. At most 5 sign-ins of a mailbox are open at once.
 * 2. The person allows access at Google, and Google sends the browser to the Mailkern host's CALLBACK_PATH with the
 *    state and a code. complete() takes each sign-in once:
 *    - it exchanges the code (with the secret and the verifier) for tokens
 *    - it checks that Gmail's scope was granted and a refresh token came
 *    - it tests the IMAP and SMTP logins with XOAUTH2 (OutboundProbes counts it, as any test)
 *    - then it makes the account, or signs the existing one in again and makes it active, with the refresh token,
 *      the client secret and the access token sealed (LinkedAccountTokens)
 *    Anything that does not work keeps nothing and says why, on the page and in signInStatus.
 * 3. The webmail asks signInStatus until the sign-in has ended.
 *
 * The calendar (#1418, slice S1): a sign-in with calendar true asks Google for the calendar scopes as well as Gmail's,
 * in one consent. The account keeps the scopes Google granted, and its calendar is on: pending with the calendar
 * scopes, scope_missing without them (the mail is linked all the same). A sign-in that turns the calendar on or off is
 * audited as mailbox.linked_account_calendar_enabled or _disabled, with the scopes it added (LinkedAccountCalendar).
 *
 * The client secret and the tokens are in no answer, log line, audit entry or page. The state is in no row, only its
 * hash. The audit has mailbox.linked_account_created with auth oauth, or mailbox.linked_account_signed_in, with the
 * mailbox as the actor. A sign-in that did not work is mailbox.linked_account_sign_in_failed, with its reason.
 */
final class LinkedAccountOAuth
{
    public const int SIGN_IN_MINUTES = 10;
    public const int MAX_OPEN_PER_MAILBOX = 5;
    private const string SIGN_IN_PREFIX = 'lsi';
    private const string VERIFIER = 'verifier';
    private const string CLEAN_UP_KEY = 'oauth-sign-in-clean-up';

    /** Why a sign-in did not link, in words for the person. */
    public const array REASONS = [
        'declined' => 'Access was not allowed at Google, so nothing was linked.',
        'google_refused' => 'Google ended the sign-in with an error, so nothing was linked. Start the sign-in again.',
        GoogleOAuth::CLIENT_REFUSED => 'Google did not take the OAuth client. Check the client ID and the client secret, and that the redirect address is registered exactly as shown.',
        GoogleOAuth::GRANT_REFUSED => 'Google did not take the sign-in\'s code. Start the sign-in again.',
        'scope_not_granted' => 'Access to Gmail was not ticked on Google\'s screen, so Mailkern cannot read or send your mail. Start again and leave Gmail ticked.',
        'no_refresh_token' => 'Google gave no lasting sign-in. Start the sign-in again.',
        'google_unavailable' => 'Google could not be reached. Try again in a minute.',
        'expired' => 'The sign-in took longer than 10 minutes. Start it again from Mailkern.',
        'unknown' => 'This sign-in is not known, or was used already. Start it again from Mailkern.',
        'rate_limited' => 'Too many accounts were tested just now. Try again later.',
        'not_linkable' => 'This account can no longer be linked to the mailbox (it is linked already, the mailbox has as many as it may, or it may not link accounts).',
        'server_unreachable' => 'Gmail\'s IMAP or SMTP server could not be reached from the mail server. Try again in a minute.',
        'check_unavailable' => 'The mail server could not be asked to test the account. Try again in a minute.',
        'sign_in_refused' => 'Gmail did not take the sign-in for IMAP or SMTP. Check that the address is the Google account you signed in with.',
        'certificate_refused' => 'Gmail\'s server certificate was not valid. Nothing was linked.',
        'tls_unavailable' => 'Gmail\'s server did not speak TLS. Nothing was linked.',
        'address_refused' => 'Gmail\'s server was not on the internet from here. Nothing was linked.',
        'check_failed' => 'Gmail did not take the login. Nothing was linked.',
    ];

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly LinkedAccountService $service,
        private readonly LinkedAccountRepository $accounts,
        private readonly LinkedAccountSignInRepository $signIns,
        private readonly LinkedAccountTokens $tokens,
        private readonly Encryptor $encryptor,
        private readonly AuditLog $audit,
        /** "https://host" Google sends the person back to (MAILSERVER_OAUTH_BASE_URL, else PUBLIC_URL); without one Google sign-in is not offered. */
        private readonly ?string $baseUrl,
        private readonly RateLimiter $limiter,
    ) {
    }

    /** The redirect address the person registers in their OAuth client, or null when Google sign-in is not offered. */
    public function redirectUri(): ?string
    {
        return $this->baseUrl === null ? null : $this->baseUrl . GoogleOAuth::CALLBACK_PATH;
    }

    /**
     * Start a sign-in. $input is either a new account (address, display_name, history_months) or linked_account (an
     * id, to sign in again), with client_id and client_secret. Signing in again may leave out the client when the
     * account keeps one. A bad field is 422 under its name. The answer holds the Google address to open.
     *
     * @param array<string, mixed> $input
     * @return array{sign_in: string, url: string, expires_at: string}
     */
    public function start(Actor $owner, array $input): array
    {
        $redirectUri = $this->redirectUri() ?? throw Failure::unavailable('oauth_unavailable', 'Google sign-in is not available on this installation: it has no HTTPS address for it (MAILSERVER_OAUTH_BASE_URL or PUBLIC_URL).');
        [$tenant, $mailbox] = $this->service->owned($owner);
        $again = null;
        $errors = [];
        $known = ['address', 'display_name', 'history_months', 'linked_account', 'client_id', 'client_secret', 'calendar'];
        foreach (array_keys($input) as $key) {
            if (!in_array($key, $known, true)) {
                $errors[] = ['pointer' => "/$key", 'code' => 'unknown_field', 'message' => "There is no field \"$key\" in a Google sign-in."];
            }
        }
        if (array_key_exists('linked_account', $input)) {
            foreach (['address', 'display_name', 'history_months'] as $field) {
                if (array_key_exists($field, $input)) {
                    $errors[] = ['pointer' => "/$field", 'code' => 'not_allowed', 'message' => 'Signing in again keeps the account as it is: change it with an update.'];
                }
            }
            $id = $input['linked_account'];
            $again = is_string($id) ? $this->accounts->find($mailbox->id, $id) : null;
            if ($again === null) {
                throw Failure::notFound('linked_account');
            }
            if ($again->preset !== GoogleOAuth::PRESET) {
                $errors[] = ['pointer' => '/linked_account', 'code' => 'not_gmail', 'message' => 'Only an account on Gmail\'s servers (the gmail preset) signs in with Google.'];
            }
            $address = $again->address;
            $displayName = $again->displayName;
            $history = $again->historyMonths;
        } else {
            $address = $input['address'] ?? null;
            if (!is_string($address) || strlen(trim($address)) > 254 || filter_var(strtolower(trim($address)), FILTER_VALIDATE_EMAIL) === false) {
                $errors[] = ['pointer' => '/address', 'code' => $address === null ? 'required' : 'format', 'message' => 'The address is required: the Gmail (or Google Workspace) address you sign in with.'];
                $address = '';
            }
            $address = strtolower(trim($address));
            $displayName = $input['display_name'] ?? null;
            if ($displayName !== null && (!is_string($displayName) || mb_strlen($displayName) > 256 || preg_match('/[\x00-\x1F\x7F]/', $displayName) === 1)) {
                $errors[] = ['pointer' => '/display_name', 'code' => 'format', 'message' => 'The display name is text of at most 256 characters, without control characters.'];
                $displayName = null;
            }
            $displayName = is_string($displayName) && trim($displayName) !== '' ? trim($displayName) : null;
            // a new account: no choice is 12 months, 0 all of it (#1155, S4)
            [$reads, $history] = LinkedAccountService::history($input['history_months'] ?? null, true);
            if (!$reads) {
                $errors[] = ['pointer' => '/history_months', 'code' => 'range', 'message' => LinkedAccountService::HISTORY_RANGE];
                $history = null;
            }
        }
        // #1418: whether Google is asked for the calendar too. Not given: a new account without it, an account signed
        // in again as it is (so signing in again never drops a calendar that is on).
        $calendar = $input['calendar'] ?? null;
        if ($calendar !== null && !is_bool($calendar)) {
            $errors[] = ['pointer' => '/calendar', 'code' => 'format', 'message' => 'calendar is true (bring the account\'s Google calendars too) or false.'];
            $calendar = null;
        }
        $calendar ??= $again !== null && $again->calendarEnabled;
        $clientId = $input['client_id'] ?? null;
        $secret = $input['client_secret'] ?? null;
        if ($again !== null && $clientId === null && $secret === null && $again->isOAuth()) {
            $clientId = $again->oauthClientId;
            $secret = $this->tokens->clientSecret($again);
            if ($secret === null) {
                $errors[] = ['pointer' => '/client_secret', 'code' => 'required', 'message' => 'This account keeps no client secret any more: give the client ID and the secret again.'];
            }
        } else {
            if (!GoogleOAuth::validClientId($clientId)) {
                $errors[] = ['pointer' => '/client_id', 'code' => $clientId === null ? 'required' : 'format', 'message' => 'The client ID is required, as Google shows it: digits, a hyphen, letters and ".apps.googleusercontent.com".'];
            }
            if (!GoogleOAuth::validClientSecret($secret)) {
                $errors[] = ['pointer' => '/client_secret', 'code' => $secret === null ? 'required' : 'format', 'message' => 'The client secret is required, as Google showed it when the client was made (printable, without spaces).'];
            }
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        /** @var string $clientId */
        /** @var string $secret */
        if ($again === null) {
            $this->service->refuseIfNotLinkable($mailbox, $address);
        }
        $now = $this->clock->now();
        $this->signIns->expire($this->db->format($now));
        if ($this->signIns->openFor($mailbox->id, $this->db->format($now)) >= self::MAX_OPEN_PER_MAILBOX) {
            throw Failure::tooManyRequests('There are ' . self::MAX_OPEN_PER_MAILBOX . ' Google sign-ins open for this mailbox already. Finish one, or wait 10 minutes.', self::SIGN_IN_MINUTES * 60, 'too_many_sign_ins');
        }
        $publicId = Ids::make(self::SIGN_IN_PREFIX, $now);
        $state = GoogleOAuth::state();
        $verifier = GoogleOAuth::verifier();
        $expires = $now->modify('+' . self::SIGN_IN_MINUTES . ' minutes');
        $this->signIns->insert([
            'public_id' => $publicId,
            'tenant_id' => $tenant->id,
            'mailbox_id' => $mailbox->id,
            'state_hash' => GoogleOAuth::stateHash($state),
            'verifier_sealed' => $this->encryptor->encrypt($verifier, self::signInContext($publicId, self::VERIFIER)),
            'linked_account_id' => $again?->id,
            'address' => $address,
            'display_name' => $displayName,
            'history_months' => $history,
            'calendar' => $calendar ? 1 : 0,
            'client_id' => $clientId,
            'secret_sealed' => $this->encryptor->encrypt($secret, self::signInContext($publicId, LinkedAccountTokens::SECRET)),
            'outcome' => LinkedAccountSignInRepository::PENDING,
            'expires_at' => $this->db->format($expires),
            'created_at' => $this->db->format($now),
        ]);
        return [
            'sign_in' => $publicId,
            'url' => GoogleOAuth::authorizeUrl($clientId, $redirectUri, $state, GoogleOAuth::challenge($verifier), $address, $calendar),
            'expires_at' => $expires->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d\TH:i:s\Z'),
        ];
    }

    /**
     * Where one of the owner's sign-ins stands: pending; linked, with the account; or failed, with the reason and its
     * words.
     *
     * @return array{state: string, linked_account: ?string, reason: ?string, message: ?string}
     */
    public function status(Actor $owner, string $signInId): array
    {
        [, $mailbox] = $this->service->owned($owner);
        $this->signIns->expire($this->db->now());
        $row = $this->signIns->find($mailbox->id, $signInId) ?? throw Failure::notFound('sign_in');
        $outcome = (string) $row['outcome'];
        $reason = $row['outcome_reason'] === null ? null : (string) $row['outcome_reason'];
        return [
            'state' => $outcome === LinkedAccountSignInRepository::WORKING ? LinkedAccountSignInRepository::PENDING : $outcome,
            'linked_account' => $row['linked_account_public_id'] === null ? null : (string) $row['linked_account_public_id'],
            'reason' => $reason,
            'message' => $reason === null ? null : (self::REASONS[$reason] ?? self::REASONS['google_refused']),
        ];
    }

    /**
     * Google's redirect back (CALLBACK_PATH): the state, and the code, or the error Google gave. Each sign-in is taken
     * once. Answers how it ended, for the page: linked with the address, or the reason it did not.
     *
     * When linked, calendar is the account's calendar state (#1418, LinkedAccountCalendar), so the page can say that a
     * calendar wanted was not allowed.
     *
     * @return array{linked: bool, reason: ?string, address: ?string, calendar?: string}
     */
    public function complete(?string $state, #[\SensitiveParameter] ?string $code, ?string $error): array
    {
        if ($state === null || $state === '' || strlen($state) > 256) {
            return ['linked' => false, 'reason' => 'unknown', 'address' => null];
        }
        $this->cleanUp();
        $row = $this->db->transaction(function () use ($state): ?array {
            $row = $this->signIns->lockByState(GoogleOAuth::stateHash($state));
            if ($row === null || $row['outcome'] !== LinkedAccountSignInRepository::PENDING) {
                return null;
            }
            // #1073: the clean-up runs once a minute, so a sign-in past its time may still be pending: it ends here
            if (new \DateTimeImmutable((string) $row['expires_at'], new \DateTimeZone('UTC')) <= $this->clock->now()) {
                $this->signIns->expire($this->db->now());
                return null;
            }
            $this->signIns->markWorking((int) $row['id']);
            return $row;
        });
        if ($row === null) {
            return ['linked' => false, 'reason' => 'unknown', 'address' => null];
        }
        $id = (int) $row['id'];
        $address = (string) $row['address'];
        $owner = Actor::mailbox((int) $row['mailbox_id'], (string) $row['mailbox_public_id'], (string) $row['mailbox_address'], (int) $row['tenant_id'], (string) $row['tenant_public_id']);
        $fail = function (string $reason) use ($id, $owner, $row, $address): array {
            $this->signIns->end($id, LinkedAccountSignInRepository::FAILED, $reason, null, $this->db->now());
            $this->audit->record($owner, (int) $row['tenant_id'], 'mailbox.linked_account_sign_in_failed', 'mailbox', (string) $row['mailbox_public_id'], ['address' => $address, 'reason' => $reason]);
            return ['linked' => false, 'reason' => $reason, 'address' => $address];
        };
        if ($error !== null) {
            return $fail($error === 'access_denied' ? 'declined' : 'google_refused');
        }
        if (!GoogleOAuth::validToken($code, GoogleOAuth::MAX_CODE)) {
            return $fail('google_refused');
        }
        /** @var string $code */
        try {
            $verifier = $this->encryptor->decrypt((string) $row['verifier_sealed'], self::signInContext((string) $row['public_id'], self::VERIFIER));
            $secret = $this->encryptor->decrypt((string) $row['secret_sealed'], self::signInContext((string) $row['public_id'], LinkedAccountTokens::SECRET));
        } catch (CryptoException) {
            return $fail('unknown');
        }
        $redirectUri = $this->redirectUri();
        if ($redirectUri === null) {
            return $fail('google_refused');
        }
        $clientId = (string) $row['client_id'];
        $tokens = $this->tokens->exchange($clientId, $secret, $code, $verifier, $redirectUri);
        if (is_string($tokens)) {
            return $fail($tokens);
        }
        try {
            [$tenant, $mailbox] = $this->service->owned($owner);
        } catch (Failure) {
            return $fail('not_linkable');
        }
        $gmail = LinkedAccountPresets::ALL[GoogleOAuth::PRESET];
        try {
            $result = $this->service->test($owner, $tenant, $mailbox, $gmail['imap'], $gmail['smtp'], $address, $tokens['access'], LinkedAccount::AUTH_OAUTH);
        } catch (Failure $f) {
            return $fail(match ($f->status) {
                429 => 'rate_limited',
                default => 'check_unavailable',
            });
        }
        if (!$result->ok()) {
            $this->service->auditTest($owner, $tenant, $mailbox, $address, $gmail['imap'], $gmail['smtp'], $result);
            $reason = $result->imap !== LinkedAccountCheckResult::OK ? $result->imap : $result->smtp;
            return $fail($reason === LinkedAccountCheckResult::UNREACHABLE ? 'server_unreachable' : $reason);
        }
        $againId = $row['linked_account_id'] === null ? null : (int) $row['linked_account_id'];
        try {
            $account = $this->db->transaction(fn (): LinkedAccount => $againId === null
                ? $this->insert($owner, $tenant, $mailbox, $row, $clientId, $secret, $tokens)
                : $this->signInAgain($owner, $tenant, $mailbox, $againId, $clientId, $secret, $tokens, (bool) $row['calendar']));
        } catch (Failure) {
            return $fail('not_linkable');
        }
        $this->tokens->keep($account, $tokens['access'], $tokens['expires_in']);
        $this->signIns->end($id, LinkedAccountSignInRepository::LINKED, null, $account->publicId, $this->db->now());
        return ['linked' => true, 'reason' => null, 'address' => $address, 'calendar' => LinkedAccountCalendar::state($account)];
    }

    /**
     * The audit of a sign-in's calendar (#1418): the calendar turned on or off by it, with the scopes it added.
     *
     * @param list<string> $added
     */
    private function auditCalendar(Actor $owner, Tenant $tenant, MailboxRecord $mailbox, LinkedAccount $account, bool $was, array $added): void
    {
        if ($account->calendarEnabled === $was) {
            return;
        }
        $this->audit->record($owner, $tenant->id, $account->calendarEnabled ? 'mailbox.linked_account_calendar_enabled' : 'mailbox.linked_account_calendar_disabled', 'mailbox', $mailbox->publicId, [
            'linked_account' => $account->publicId, 'address' => $account->address, 'via' => 'sign_in',
            'state' => LinkedAccountCalendar::state($account), 'scopes_added' => $added,
        ]);
    }

    /**
     * @param array<string, mixed> $row the sign-in
     * @param array{access: string, expires_in: int, refresh: string, scope: string} $tokens
     */
    private function insert(Actor $owner, Tenant $tenant, MailboxRecord $found, array $row, string $clientId, #[\SensitiveParameter] string $secret, #[\SensitiveParameter] array $tokens): LinkedAccount
    {
        $mailbox = $this->service->lockedMailbox($found->id);
        $address = (string) $row['address'];
        $this->service->refuseIfNotLinkable($mailbox, $address);
        $gmail = LinkedAccountPresets::ALL[GoogleOAuth::PRESET];
        $publicId = Ids::make(LinkedAccountService::PREFIX, $this->clock->now());
        $now = $this->db->now();
        $id = $this->accounts->insert([
            'public_id' => $publicId,
            'tenant_id' => $tenant->id,
            'mailbox_id' => $mailbox->id,
            'store_id' => MailDirectory::storeId(),
            'address' => $address,
            'display_name' => $row['display_name'],
            'preset' => GoogleOAuth::PRESET,
            'username' => $address,
            'imap_host' => $gmail['imap']['host'],
            'imap_port' => $gmail['imap']['port'],
            'smtp_host' => $gmail['smtp']['host'],
            'smtp_port' => $gmail['smtp']['port'],
            'smtp_security' => $gmail['smtp']['security'],
            'auth' => LinkedAccount::AUTH_OAUTH,
            'password_sealed' => $this->tokens->seal($publicId, LinkedAccountTokens::REFRESH, $tokens['refresh']),
            'password_sealed_at' => $now,
            'oauth_client_id' => $clientId,
            'oauth_secret_sealed' => $this->tokens->seal($publicId, LinkedAccountTokens::SECRET, $secret),
            'oauth_scopes' => $tokens['scope'],
            ...LinkedAccountCalendar::columns((bool) $row['calendar'], $tokens['scope']),
            'history_months' => $row['history_months'] === null ? null : (int) $row['history_months'],
            'state' => LinkedAccount::ACTIVE,
            'last_checked_at' => $now,
            'last_check_imap' => LinkedAccountCheckResult::OK,
            'last_check_smtp' => LinkedAccountCheckResult::OK,
            'created_at' => $now,
            'created_by_label' => $owner->labelIn($tenant->id),
            'updated_at' => $now,
        ]);
        $this->audit->record($owner, $tenant->id, 'mailbox.linked_account_created', 'mailbox', $mailbox->publicId, [
            'linked_account' => $publicId, 'address' => $address, 'preset' => GoogleOAuth::PRESET, 'auth' => LinkedAccount::AUTH_OAUTH,
            'oauth_client' => $clientId, 'imap' => $gmail['imap']['host'] . ':' . $gmail['imap']['port'], 'smtp' => $gmail['smtp']['host'] . ':' . $gmail['smtp']['port'],
            'scopes' => GoogleOAuth::granted($tokens['scope']),
        ]);
        $account = $this->accounts->lock($id) ?? throw new \LogicException('The new linked account is not found.');
        $this->auditCalendar($owner, $tenant, $mailbox, $account, false, GoogleOAuth::granted($tokens['scope']));
        return $account;
    }

    /**
     * Sign an existing account in again: it now signs in with Google (a password account on Gmail moves to it), with
     * the new tokens and client, and is active again, unless the person had paused it. Its calendar is as the sign-in
     * asked (#1418: "Add calendar" is a sign-in again with the calendar), with the scopes Google granted this time.
     *
     * @param array{access: string, expires_in: int, refresh: string, scope: string} $tokens
     */
    private function signInAgain(Actor $owner, Tenant $tenant, MailboxRecord $mailbox, int $accountId, string $clientId, #[\SensitiveParameter] string $secret, #[\SensitiveParameter] array $tokens, bool $calendar): LinkedAccount
    {
        $current = $this->accounts->lock($accountId) ?? throw Failure::notFound('linked_account');
        if ($current->mailboxId !== $mailbox->id) {
            throw Failure::notFound('linked_account');
        }
        $gmail = LinkedAccountPresets::ALL[GoogleOAuth::PRESET];
        $now = $this->db->now();
        $byPerson = $current->state === LinkedAccount::PAUSED && $current->stateReason === 'by_person';
        $this->accounts->update($current->id, $current->version, [
            'auth' => LinkedAccount::AUTH_OAUTH,
            'preset' => GoogleOAuth::PRESET,
            'username' => $current->address,
            'imap_host' => $gmail['imap']['host'], 'imap_port' => $gmail['imap']['port'],
            'smtp_host' => $gmail['smtp']['host'], 'smtp_port' => $gmail['smtp']['port'], 'smtp_security' => $gmail['smtp']['security'],
            'password_sealed' => $this->tokens->seal($current->publicId, LinkedAccountTokens::REFRESH, $tokens['refresh']),
            'password_sealed_at' => $now,
            'oauth_client_id' => $clientId,
            'oauth_secret_sealed' => $this->tokens->seal($current->publicId, LinkedAccountTokens::SECRET, $secret),
            'oauth_scopes' => $tokens['scope'],
            ...LinkedAccountCalendar::columns($calendar, $tokens['scope']),
            'state' => $byPerson ? LinkedAccount::PAUSED : LinkedAccount::ACTIVE,
            'state_reason' => $byPerson ? 'by_person' : null,
            'last_checked_at' => $now, 'last_check_imap' => LinkedAccountCheckResult::OK, 'last_check_smtp' => LinkedAccountCheckResult::OK,
        ]) || throw new \LogicException('The linked account changed under its lock.');
        $granted = GoogleOAuth::granted($tokens['scope']);
        $added = array_values(array_diff($granted, GoogleOAuth::granted($current->oauthScopes)));
        $this->audit->record($owner, $tenant->id, 'mailbox.linked_account_signed_in', 'mailbox', $mailbox->publicId, [
            'linked_account' => $current->publicId, 'address' => $current->address, 'oauth_client' => $clientId,
            'scopes' => $granted, 'scopes_added' => $added,
            'was' => ['auth' => $current->auth, 'state' => $current->state, 'state_reason' => $current->stateReason, 'calendar' => LinkedAccountCalendar::state($current)],
        ]);
        $account = $this->accounts->lock($current->id) ?? throw Failure::notFound('linked_account');
        $this->auditCalendar($owner, $tenant, $mailbox, $account, $current->calendarEnabled, $added);
        return $account;
    }

    /**
     * Sign-ins past their time end as expired, and ended ones go an hour on (#1073): at most once a minute for the
     * installation, not on every call of the public callback. Without Redis to tell, it runs.
     */
    private function cleanUp(): void
    {
        try {
            [$due] = $this->limiter->hit(self::CLEAN_UP_KEY, 1, 60, $this->clock->now()->getTimestamp());
        } catch (\Throwable) {
            $due = true;
        }
        if (!$due) {
            return;
        }
        $this->signIns->expire($this->db->now());
        $this->signIns->purge($this->db->format($this->clock->now()->modify('-1 hour')));
    }

    private static function signInContext(string $publicId, string $purpose): string
    {
        return "linked_account_sign_in:$publicId:$purpose";
    }
}
