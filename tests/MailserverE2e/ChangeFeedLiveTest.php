<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\ImapClient;
use Mailkern\Tests\Support\SmtpClient;

/**
 * The change feed against a real mk-mail (work item #1548, slice S6; docs/MAILSERVER.md section 1, "The change
 * feed"): a change in the control plane counts in mk-mail within seconds, not when its cached answer runs out
 * (5 minutes for a login). mk-mail polls every 5 s, so each check here waits at most 10 s.
 */
final class ChangeFeedLiveTest extends MailserverLiveCase
{
    private const float WITHIN = 10.0;

    /**
     * 36. A password changed over the API: the old password fails over IMAP and JMAP within 10 s, and an open IMAP
     * session of that mailbox ends (BYE), while another mailbox's session stays open.
     */
    public function testANewPasswordRevokesTheOldOneAndItsSessions(): void
    {
        $t = $this->tenantWithMailboxes('feed.mailkern-e2e.example', 'Feed', ['one', 'two']);
        [$one, $two] = $t['mailboxes'];
        $open = $this->imap();
        self::assertSame('OK', $open->login($one['address'], $one['password'])['status']);
        $other = $this->imap();
        self::assertSame('OK', $other->login($two['address'], $two['password'])['status']);
        // a JMAP login is cached as well
        self::assertSame(200, $this->jmap($one['address'], $one['password'])->request('GET', '/.well-known/jmap')['status']);

        $mailboxes = $this->services->mailboxService();
        $id = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', [$one['address']]);
        $version = $mailboxes->get(Actor::system(), $t['tenant'], $id)->version;
        $mailboxes->update(Actor::system(), $t['tenant'], $id, $version, ['password' => 'a-new-password-for-the-feed-test']);

        // one connection for the checks: IMAP limits new connections per source and minute
        $this->waitFor(fn (): bool => $this->jmap($one['address'], $one['password'])->request('GET', '/.well-known/jmap')['status'] === 401, 'the old password to fail over JMAP', self::WITHIN);
        $this->waitFor(fn (): bool => !self::alive($open), 'the open IMAP session to end', self::WITHIN);
        self::assertTrue(self::alive($other), "another mailbox's session stays open");
        $other->logout();
        $imap = $this->imap();
        self::assertSame('NO', $imap->login($one['address'], $one['password'])['status'], 'the old password fails over IMAP');
        self::assertSame('OK', $imap->login($one['address'], 'a-new-password-for-the-feed-test')['status'], 'the new password works at once');
        $imap->logout();
    }

    /**
     * 37. A removed alias no longer takes mail within 10 s, and a suspended tenant's mail waits (451) within 10 s.
     */
    public function testARemovedAliasAndASuspendedTenantCountWithinSeconds(): void
    {
        $t = $this->tenantWithMailboxes('feed-alias.mailkern-e2e.example', 'Feed Alias', ['one']);
        [$one] = $t['mailboxes'];
        $mailboxes = $this->services->mailboxService();
        $id = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', [$one['address']]);
        $alias = 'sales@feed-alias.mailkern-e2e.example';
        $mailboxes->update(Actor::system(), $t['tenant'], $id, $mailboxes->get(Actor::system(), $t['tenant'], $id)->version, ['aliases' => [$alias]]);
        $this->waitFor(fn (): bool => $this->rcpt($alias) === 250, 'the new alias to take mail', self::WITHIN);

        $mailboxes->update(Actor::system(), $t['tenant'], $id, $mailboxes->get(Actor::system(), $t['tenant'], $id)->version, ['aliases' => []]);
        $this->waitFor(fn (): bool => $this->rcpt($alias) === 550, 'the removed alias to be refused', self::WITHIN);
        self::assertSame(250, $this->rcpt($one['address']));

        $tenants = $this->services->tenantService();
        $tenants->update(Actor::system(), $t['tenant'], $tenants->get(Actor::system(), $t['tenant'])->version, ['status' => 'suspended']);
        $this->waitFor(fn (): bool => $this->rcpt($one['address']) === 451, "the suspended tenant's mail to wait", self::WITHIN);
    }

    /** The answer to RCPT TO for the address, on port 25. */
    private function rcpt(string $to): int
    {
        $smtp = new SmtpClient($this->host . ':25');
        $smtp->ehlo('sender.mailkern-e2e.example');
        $smtp->send('MAIL FROM:<sender@sender.mailkern-e2e.example>');
        $code = $smtp->send("RCPT TO:<$to>")['code'];
        $smtp->quit();
        return $code;
    }

    /** Whether an IMAP session still answers; one that said BYE and closed does not. */
    private static function alive(ImapClient $imap): bool
    {
        try {
            return $imap->command('NOOP')['status'] === 'OK';
        } catch (\Throwable) {
            return false;
        }
    }
}
