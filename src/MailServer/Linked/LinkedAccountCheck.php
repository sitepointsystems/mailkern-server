<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

/**
 * The connection test of a linked account (work item #1031, slice L1): the mail server logs in to the account's IMAP
 * server and to its SMTP server, both over TLS, and logs out; no message is read or sent. The secret is passed on
 * for the test and for nothing else: never logged, kept or put in an exception's message.
 *
 * $auth is how the account logs in (#1036): LinkedAccount::AUTH_PASSWORD, where $secret is the password, or
 * LinkedAccount::AUTH_OAUTH, where $secret is an OAuth access token and both logins are SASL XOAUTH2.
 */
interface LinkedAccountCheck
{
    /**
     * Each half is ok, refused with its reason, or unreachable. \RuntimeException when the mail server itself cannot
     * be asked now.
     *
     * @param array{host: string, port: int} $imap
     * @param array{host: string, port: int, security: string} $smtp
     */
    public function check(array $imap, array $smtp, string $username, #[\SensitiveParameter] string $secret, string $auth = LinkedAccount::AUTH_PASSWORD): LinkedAccountCheckResult;
}
