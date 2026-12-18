<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

/**
 * The check of an IMAP account before an import from it is taken (M8.5 slice I5, docs/MAILSERVER.md section 7): the
 * mail server logs in over TLS with the user name and the password supplied, opens the INBOX read only, and logs out.
 * A wrong password is told at once, not at the import's first run. The password is passed on for the check and for
 * nothing else: never logged, kept or put in an exception's message.
 */
interface ImapAccountCheck
{
    /**
     * Throws MailImportRefused with its reason (sign_in_refused, certificate_refused, tls_unavailable,
     * address_refused) when the server refuses the account; ImapServerUnreachable when the mail server could not reach
     * it now; another \RuntimeException when the mail server cannot be asked now.
     */
    public function check(string $host, int $port, string $username, #[\SensitiveParameter] string $password): void;
}
