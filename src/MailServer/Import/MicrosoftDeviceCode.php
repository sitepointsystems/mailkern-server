<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

/**
 * Microsoft's public device code endpoint, asked by the test of a Microsoft 365 app (#1095): the same first call a
 * sign-in makes, with the same permissions asked for. It takes no secret and changes nothing; the code it gives is
 * thrown away and runs out by itself.
 *
 * The real one is CurlMicrosoftDeviceCode. The test environment gets NoLiveMicrosoftDeviceCode, which refuses every call.
 */
interface MicrosoftDeviceCode
{
    public const string HOST = 'login.microsoftonline.com';
    /** The tenant asked when an app names none, as mk-mail does (graph.DefaultTenant). */
    public const string ANY_TENANT = 'organizations';
    /**
     * What a sign-in asks for, as mk-mail does for an import with the page's ticks as they open: the mail, the
     * contacts, the calendars and the notes (graph.Scope, graph.ContactsPermission, #1147 S4, graph.CalendarsPermission
     * and graph.NotesPermission, #1697).
     */
    public const string SCOPE = 'https://graph.microsoft.com/Mail.Read offline_access openid profile https://graph.microsoft.com/Contacts.Read https://graph.microsoft.com/Calendars.Read https://graph.microsoft.com/ShortNotes.Read';

    /**
     * @return array{status: int, body: array<string, mixed>} the status, and the JSON object answered ([] when none)
     * @throws \RuntimeException when no answer came (connection, TLS, timeout)
     */
    public function ask(Microsoft365App $app): array;
}
