<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

/**
 * Where an import's mail comes from, as far as the control plane deals with it (M8.5, docs/MAILSERVER.md section 7):
 * the sign-in that gives Mailkern read access to the source mailbox. Fetching and writing the mail is the mail
 * server's import engine (slice I2) and its source (Microsoft Graph, slice I3; IMAP, slice I5).
 *
 * The sign-in is a device sign-in (OAuth 2.0 device authorisation, RFC 8628): beginSignIn gives the person who owns
 * the source mailbox a short code and an address to enter it at, and a handle (the device code) that only the control
 * plane keeps, sealed; pollSignIn asks with that handle whether they approved. Neither the handle nor the refresh token
 * a sign-in gives is ever logged, shown or put in the audit.
 */
interface MailImportSource
{
    /** The source's name in the API: microsoft_365. */
    public function kind(): string;

    /**
     * Start a sign-in, with the tenant's own app or, null, the mail server's (#1095). $archive is a sign-in for an
     * import that reads the Online Archive too (#1117): it asks the permission that finds the archive as well.
     * $contacts is one for an import that brings the contacts too (#1147): it asks Contacts.Read as well. $calendar is
     * one for an import that brings the calendars too (#1697): it asks Calendars.Read as well. $notes is
     * the same for Outlook's sticky notes and ShortNotes.Read. $mailbox is the address of the shared mailbox an import
     * reads instead of the person's own (#1855): it asks Mail.Read.Shared as well. Throws MailImportRefused when the
     * source refuses to start one.
     */
    public function beginSignIn(?Microsoft365App $app, bool $archive = false, bool $contacts = false, bool $calendar = false, bool $notes = false, ?string $mailbox = null): MailImportSignIn;

    /**
     * Whether the person approved the sign-in started with $handle, $app, $archive, $contacts, $calendar, $notes and $mailbox: null while
     * they have not yet, the grant when they have. Throws MailImportRefused when they declined, the code expired, an administrator has to
     * consent first (admin_consent_required), or the source refuses it otherwise.
     */
    public function pollSignIn(#[\SensitiveParameter] string $handle, ?Microsoft365App $app, bool $archive = false, bool $contacts = false, bool $calendar = false, bool $notes = false, ?string $mailbox = null): ?MailImportGrant;
}
