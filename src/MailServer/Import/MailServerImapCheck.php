<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

use Mailkern\MailServer\MailboxData;
use Mailkern\MailServer\MailServerUnavailable;

/**
 * The IMAP account check made by mk-mail (M8.5 slice I5; mailserver/internal/migrate/imap), on its internal port:
 * imports/imap/check answers ok, or refused with the reason. 502 (the IMAP server cannot be reached now), a mail
 * server that does not answer, and any other answer are "cannot be asked now".
 */
final class MailServerImapCheck implements ImapAccountCheck
{
    public const string CHECK = 'imports/imap/check';

    /** What each refusal says to the person who started the import. */
    private const array SAID = [
        'sign_in_refused' => 'The IMAP server refused the login: check the user name and the password (an app password, where the provider has them).',
        'certificate_refused' => 'The IMAP server\'s certificate is not valid for its host name. The import connects only to a server with a valid certificate.',
        'tls_unavailable' => 'Nothing speaks IMAP over TLS on that port. The import connects over TLS only, usually on port 993.',
        'address_refused' => 'The host is not on the internet (a private or local address). The import does not connect there.',
    ];

    public function __construct(private readonly MailboxData $mailServer)
    {
    }

    public function check(string $host, int $port, string $username, #[\SensitiveParameter] string $password): void
    {
        try {
            $answer = $this->mailServer->post(self::CHECK, ['host' => $host, 'port' => $port, 'username' => $username, 'password' => $password]);
        } catch (MailServerUnavailable $e) {
            throw new \RuntimeException('The mail server did not answer.', 0, $e);
        }
        $body = $answer['body'];
        if ($answer['status'] === 422) {
            throw new MailImportRefused('sign_in_refused', 'The mail server does not take this account: check the host and the user name.');
        }
        if ($answer['status'] === 502) {
            throw new ImapServerUnreachable('The IMAP server could not be reached from the mail server.');
        }
        if ($answer['status'] !== 200) {
            throw new \RuntimeException("The mail server answered {$answer['status']}.");
        }
        switch ($body['state'] ?? null) {
            case 'ok':
                return;
            case 'refused':
                $reason = is_string($body['reason'] ?? null) && isset(self::SAID[$body['reason']]) ? $body['reason'] : 'sign_in_refused';
                throw new MailImportRefused($reason, self::SAID[$reason]);
        }
        throw new \RuntimeException('The mail server answered a check that cannot be read.');
    }
}
