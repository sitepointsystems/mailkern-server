<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

use Mailkern\Kernel\Clock;
use Mailkern\MailServer\MailboxData;
use Mailkern\MailServer\MailServerUnavailable;

/**
 * The Microsoft 365 source (M8.5 slice I3, docs/MAILSERVER.md section 7): its device sign-in is made by mk-mail
 * (mailserver/internal/migrate/graph) on its internal port, with an app registered in Microsoft Entra (a public client
 * with Mail.Read and offline_access, Contacts.Read for the contacts, Calendars.Read for the calendars and
 * ShortNotes.Read for the notes): the tenant's own, named in each call (#1095), or else the mail server's (MK_MAIL_M365_CLIENT_ID).
 *
 * - imports/microsoft365/sign-in: starts one; mk-mail answers the code, the address and the handle (the device code).
 * - imports/microsoft365/sign-in/poll: asks with the handle; pending, approved (with the refresh token and the
 *   account), declined, expired, consent_required (an administrator has to consent first, #1117) or refused.
 *
 * An import that reads the Online Archive too (#1117, a Microsoft preview) adds "archive": true to both calls, and
 * mk-mail then asks User.Read.All as well, which delegated always needs an administrator's consent. An import that
 * brings the contacts too (#1147 S4) adds "contacts": true, and mk-mail asks Contacts.Read as well (no administrator);
 * one that brings the calendars too (#1697 S4) adds "calendar": true, for Calendars.Read, and one that
 * brings the notes "notes": true, for ShortNotes.Read (no administrator either). An import that reads a shared mailbox
 * (#1855) adds "mailbox", its address, for Mail.Read.Shared (no administrator either).
 *
 * 503 not_configured is a call without an app to a mail server that has none: the sign-in is refused, and says so. A mail server or a
 * Microsoft that does not answer is a refusal at the start (the person tries again) and "ask again later" while
 * polling. The handle and the token are never logged; this class only passes them on.
 */
final class MailServerMicrosoft365Source implements MailImportSource
{
    public const string SIGN_IN = 'imports/microsoft365/sign-in';
    public const string POLL = 'imports/microsoft365/sign-in/poll';

    public function __construct(
        private readonly MailboxData $mailServer,
        private readonly Clock $clock,
    ) {
    }

    public function kind(): string
    {
        return MailImportSources::MICROSOFT_365;
    }

    public function beginSignIn(?Microsoft365App $app, bool $archive = false, bool $contacts = false, bool $calendar = false, bool $notes = false, ?string $mailbox = null): MailImportSignIn
    {
        try {
            $answer = $this->mailServer->post(self::SIGN_IN, self::body($app, $archive, $contacts, $calendar, $notes, $mailbox));
        } catch (MailServerUnavailable) {
            throw new MailImportRefused('sign_in_refused', 'The mail server did not answer. Try again in a minute.');
        }
        $body = $answer['body'];
        if ($answer['status'] === 503 && ($body['code'] ?? null) === 'not_configured') {
            throw new MailImportRefused('sign_in_refused', 'Importing from Microsoft 365 is not set up yet: enter your Microsoft 365 app under Import sources first.');
        }
        if ($answer['status'] !== 201) {
            throw new MailImportRefused('sign_in_refused', $app === null
                ? 'Microsoft 365 did not start a sign-in with this mail server\'s app. If it fails again in a minute, the likely cause is the app\'s tenant setting: an app registered for one organisation only needs that organisation\'s Directory (tenant) ID in MK_MAIL_M365_TENANT, and imports only that organisation\'s mailboxes. You can also enter your own Microsoft 365 app under Import sources and test it there.'
                : 'Microsoft 365 did not start a sign-in with your Microsoft 365 app. Test the app under Import sources, or try again in a minute.');
        }
        $expiresIn = $body['expires_in'] ?? null;
        if (!is_string($body['user_code'] ?? null) || !is_string($body['verification_uri'] ?? null) || !is_string($body['handle'] ?? null) || !is_int($expiresIn) || $expiresIn < 1) {
            throw new MailImportRefused('sign_in_refused', 'The mail server answered a sign-in that cannot be used.');
        }
        try {
            return new MailImportSignIn(
                $body['user_code'],
                $body['verification_uri'],
                $this->clock->now()->modify('+' . min($expiresIn, 3600) . ' seconds'),
                $body['handle'],
            );
        } catch (\InvalidArgumentException) {
            throw new MailImportRefused('sign_in_refused', 'The mail server answered a sign-in that cannot be used.');
        }
    }

    public function pollSignIn(#[\SensitiveParameter] string $handle, ?Microsoft365App $app, bool $archive = false, bool $contacts = false, bool $calendar = false, bool $notes = false, ?string $mailbox = null): ?MailImportGrant
    {
        try {
            $answer = $this->mailServer->post(self::POLL, ['handle' => $handle] + self::body($app, $archive, $contacts, $calendar, $notes, $mailbox));
        } catch (MailServerUnavailable $e) {
            throw new \RuntimeException('The mail server did not answer.', 0, $e);
        }
        if ($answer['status'] === 503 && ($answer['body']['code'] ?? null) === 'not_configured') {
            throw new MailImportRefused('sign_in_refused', 'Importing from Microsoft 365 is not set up on this mail server any more.');
        }
        if ($answer['status'] !== 200) {
            throw new \RuntimeException("The mail server answered {$answer['status']}."); // asked again at the next run
        }
        $body = $answer['body'];
        switch ($body['state'] ?? null) {
            case 'pending':
                return null;
            case 'approved':
                $token = $body['refresh_token'] ?? null;
                $account = $body['account'] ?? null;
                if (!is_string($token) || $token === '' || ($account !== null && !is_string($account))) {
                    throw new MailImportRefused('sign_in_refused', 'The sign-in gave no token that can be used.');
                }
                return new MailImportGrant($token, $account);
            case 'declined':
                throw new MailImportRefused('sign_in_declined', 'The person declined the sign-in at Microsoft.');
            case 'expired':
                throw new MailImportRefused('sign_in_expired', 'The sign-in code expired before it was entered.');
            case 'consent_required':
                throw new MailImportRefused('admin_consent_required', $archive ? self::ARCHIVE_CONSENT : self::CONSENT);
            default:
                throw new MailImportRefused('sign_in_refused', 'Microsoft refused the sign-in.');
        }
    }

    /** #1117: what the person is told when Microsoft asks an administrator to consent first, for an import with the archive. */
    public const string ARCHIVE_CONSENT = 'Microsoft asks an administrator of your organisation to approve the app first. Including the Online Archive needs one more permission, User.Read.All (Read all users\' full profiles), and only an administrator can grant it. Ask a Microsoft 365 administrator to grant admin consent for the app in Microsoft Entra (Enterprise applications, the app, Permissions), then start the import again. Or start it again without "Include the Online Archive": the main mailbox does not need that permission.';

    /** The same for an import without the archive: the app's own permissions need an administrator in this organisation. */
    public const string CONSENT = 'Microsoft asks an administrator of your organisation to approve the app first: this organisation does not let people consent to apps themselves. Ask a Microsoft 365 administrator to grant admin consent for the app in Microsoft Entra (Enterprise applications, the app, Permissions), then start the import again.';

    /**
     * The body of both calls besides the handle: the app when the tenant has its own, "archive": true only for an
     * import that reads the Online Archive (#1117), "contacts": true only for one that brings the contacts (#1147) and
     * "calendar": true or "notes": true only for one that brings those (#1697), "mailbox" only for one
     * that reads that shared mailbox (#1855), so every other call is as it was.
     *
     * @return array<string, mixed>
     */
    private static function body(?Microsoft365App $app, bool $archive, bool $contacts, bool $calendar, bool $notes, ?string $mailbox): array
    {
        return ($app === null ? [] : ['app' => $app->toArray()]) + ($archive ? ['archive' => true] : [])
            + ($contacts ? ['contacts' => true] : []) + ($calendar ? ['calendar' => true] : [])
            + ($notes ? ['notes' => true] : []) + ($mailbox !== null ? ['mailbox' => $mailbox] : []);
    }
}
