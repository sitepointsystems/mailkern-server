<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\MailServer\MailboxData;
use Mailkern\MailServer\MailServerUnavailable;

/**
 * The connection test of a linked account made by mk-mail (work item #1031; mailserver/internal/linked), on its
 * internal port: linked-accounts/check answers each server's state. A mail server that does not answer, and any answer
 * that does not read, are "cannot be asked now".
 */
final class MailServerLinkedAccountCheck implements LinkedAccountCheck
{
    public const string CHECK = 'linked-accounts/check';

    public function __construct(private readonly MailboxData $mailServer)
    {
    }

    public function check(array $imap, array $smtp, string $username, #[\SensitiveParameter] string $secret, string $auth = LinkedAccount::AUTH_PASSWORD): LinkedAccountCheckResult
    {
        // #1036: an account that signs in with Google sends its access token instead, and mk-mail logs in with XOAUTH2
        $field = $auth === LinkedAccount::AUTH_OAUTH ? 'access_token' : 'password';
        try {
            $answer = $this->mailServer->post(self::CHECK, [
                'imap' => ['host' => $imap['host'], 'port' => $imap['port'], 'username' => $username, $field => $secret],
                'smtp' => ['host' => $smtp['host'], 'port' => $smtp['port'], 'security' => $smtp['security'], 'username' => $username, $field => $secret],
            ]);
        } catch (MailServerUnavailable $e) {
            throw new \RuntimeException('The mail server did not answer.', 0, $e);
        }
        if ($answer['status'] === 422) {
            // The mail server does not take the account's fields, which the control plane checked: as a refused login.
            return new LinkedAccountCheckResult('sign_in_refused', 'sign_in_refused');
        }
        if ($answer['status'] !== 200) {
            throw new \RuntimeException("The mail server answered {$answer['status']}.");
        }
        return new LinkedAccountCheckResult(self::outcome($answer['body']['imap'] ?? null), self::outcome($answer['body']['smtp'] ?? null));
    }

    private static function outcome(mixed $part): string
    {
        if (!is_array($part)) {
            throw new \RuntimeException('The mail server answered a check that cannot be read.');
        }
        return match ($part['state'] ?? null) {
            'ok' => LinkedAccountCheckResult::OK,
            'unreachable' => LinkedAccountCheckResult::UNREACHABLE,
            'refused' => is_string($part['reason'] ?? null) && in_array($part['reason'], LinkedAccountCheckResult::REASONS, true) ? $part['reason'] : 'sign_in_refused',
            default => throw new \RuntimeException('The mail server answered a check that cannot be read.'),
        };
    }
}
