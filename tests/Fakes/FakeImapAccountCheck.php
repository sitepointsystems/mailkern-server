<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\MailServer\Import\ImapAccountCheck;

/**
 * The IMAP account check with no network (M8.5 slice I5): it takes the accounts a test names, with their password,
 * and answers what the test sets for any other. Records the accounts it was asked about, without their passwords.
 */
final class FakeImapAccountCheck implements ImapAccountCheck
{
    /** @var array<string, string> "<host>:<port>/<user name>" => password */
    public array $accounts = [];

    /** @var list<string> the accounts asked about, "<host>:<port>/<user name>" */
    public array $asked = [];

    /** What an account it does not know gets: a refusal (MailImportRefused) or "cannot be asked" (\RuntimeException). */
    public ?\RuntimeException $otherwise = null;

    public function check(string $host, int $port, string $username, #[\SensitiveParameter] string $password): void
    {
        $key = "$host:$port/$username";
        $this->asked[] = $key;
        if (($this->accounts[$key] ?? null) === $password) {
            return;
        }
        throw $this->otherwise ?? new \Mailkern\MailServer\Import\MailImportRefused('sign_in_refused', 'The IMAP server refused the login.');
    }
}
