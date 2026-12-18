<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\MailServer\Linked\LinkedAccount;
use Mailkern\MailServer\Linked\LinkedAccountCheck;
use Mailkern\MailServer\Linked\LinkedAccountCheckResult;

/**
 * The connection test of a linked account with no network (#1031): each server takes the logins a test names, with
 * their password, and answers what the test sets for any other. Records the servers and user names it was asked
 * about, never the passwords.
 */
final class FakeLinkedAccountCheck implements LinkedAccountCheck
{
    /** @var array<string, string> "<host>:<port>/<user name>" => password, for IMAP and SMTP servers alike */
    public array $logins = [];

    /** What a login it does not know gets: a refusal's reason, or unreachable. */
    public string $otherwise = 'sign_in_refused';

    /** @var array<string, string> "<host>:<port>" => an outcome that server gives whatever the login */
    public array $servers = [];

    /** When set, the mail server itself cannot be asked. */
    public bool $down = false;

    /** @var list<string> "imap <host>:<port>/<user> smtp <host>:<port>/<security>/<user>" */
    public array $asked = [];

    /**
     * Whether both servers take an access token over XOAUTH2 (#1036), for any user name. The fake OAuth server makes
     * its tokens per test, so a test points this at the ones it has handed out. Unset: none is taken.
     *
     * @var (\Closure(string): bool)|null
     */
    public ?\Closure $takesToken = null;

    public function check(array $imap, array $smtp, string $username, #[\SensitiveParameter] string $secret, string $auth = LinkedAccount::AUTH_PASSWORD): LinkedAccountCheckResult
    {
        if ($this->down) {
            throw new \RuntimeException('The mail server did not answer.');
        }
        $how = $auth === LinkedAccount::AUTH_OAUTH ? ' xoauth2' : '';
        $this->asked[] = "imap {$imap['host']}:{$imap['port']}/$username smtp {$smtp['host']}:{$smtp['port']}/{$smtp['security']}/$username$how";
        return new LinkedAccountCheckResult($this->outcome($imap['host'] . ':' . $imap['port'], $username, $secret, $auth), $this->outcome($smtp['host'] . ':' . $smtp['port'], $username, $secret, $auth));
    }

    private function outcome(string $server, string $username, string $secret, string $auth): string
    {
        if (isset($this->servers[$server])) {
            return $this->servers[$server];
        }
        if ($auth === LinkedAccount::AUTH_OAUTH) {
            return $this->takesToken !== null && ($this->takesToken)($secret) ? LinkedAccountCheckResult::OK : $this->otherwise;
        }
        return ($this->logins["$server/$username"] ?? null) === $secret ? LinkedAccountCheckResult::OK : $this->otherwise;
    }
}
