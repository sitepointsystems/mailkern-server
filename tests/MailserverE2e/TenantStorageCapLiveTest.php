<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\SmtpClient;

/**
 * The tenant's mail storage cap against a real mk-mail (#1550 S6; docs/MAILSERVER.md section 2, "Quotas"). The cap
 * covers every mailbox of the tenant together: a mailbox with room of its own is refused once its tenant is full, and
 * room made in another of the tenant's mailboxes lets it receive again. Another tenant is not affected. The tenant
 * is made after mk-mail started, so this also proves its count needs no restart. The messages are our own words.
 */
final class TenantStorageCapLiveTest extends MailserverLiveCase
{
    private const string SENDER = 'sender@sender.mailkern-e2e.example';

    /**
     * 38. A cap of two messages: two to mailbox A fill the tenant, RCPT for mailbox B then gets 452 4.2.2 while the
     * other tenant receives; expunging one of A's lets B receive again.
     */
    public function testTheCapCoversEveryMailboxOfTheTenant(): void
    {
        $t = $this->tenantWithMailboxes('cap.mailkern-e2e.example', 'Capped', ['a', 'b']);
        [$a, $b] = $t['mailboxes'];
        $other = $this->tenantWithMailboxes('uncapped.mailkern-e2e.example', 'Uncapped', ['inbox']);
        $inbox = $other['mailboxes'][0];
        // before mk-mail first asks for these mailboxes, so its cached answer carries the cap
        $tenant = $this->services->tenantRepository()->find($t['tenant']) ?? self::fail('no tenant');
        $this->services->tenantService()->update(Actor::system(), $tenant->publicId, $tenant->version, ['limits' => ['mail_storage_messages' => 2]]);

        $this->deliver(self::SENDER, $a['address'], $t['store'], $a['store'], $this->message($a['address'], 'first'));
        // the tenant is counted in the background after its first check; the second message waits for nothing
        $this->deliver(self::SENDER, $a['address'], $t['store'], $a['store'], $this->message($a['address'], 'second'));

        // mailbox B has no quota of its own, but its tenant holds two messages of two
        $this->waitFor(fn (): bool => $this->rcpt($b['address'])['code'] === 452, 'RCPT for mailbox B to be refused for the full tenant', 30);
        $refused = $this->rcpt($b['address']);
        self::assertSame(452, $refused['code'], $refused['text']);
        self::assertStringContainsString('4.2.2', $refused['text']);
        self::assertStringContainsString('storage is full', $refused['text']);

        // the other tenant receives throughout
        $this->deliver(self::SENDER, $inbox['address'], $other['store'], $inbox['store'], $this->message($inbox['address'], 'elsewhere'));

        // room made in A lets B receive again
        $imap = $this->imap();
        self::assertSame('OK', $imap->login($a['address'], $a['password'])['status']);
        self::assertSame('OK', $imap->command('SELECT INBOX')['status']);
        self::assertSame('OK', $imap->command('UID STORE 1:* +FLAGS.SILENT (\\Deleted)')['status']);
        self::assertSame('OK', $imap->command('EXPUNGE')['status']);
        $imap->logout();
        $this->deliver(self::SENDER, $b['address'], $t['store'], $b['store'], $this->message($b['address'], 'room again'));
        self::assertCount(1, $this->storedMessages($t['store'], $b['store']));
    }

    /** @return array{code: int, text: string} the answer to RCPT TO for $to, in a session that sends nothing */
    private function rcpt(string $to): array
    {
        $smtp = new SmtpClient($this->host . ':25');
        self::assertSame(250, $smtp->ehlo('sender.mailkern-e2e.example')['code']);
        self::assertSame(250, $smtp->send('MAIL FROM:<' . self::SENDER . '>')['code']);
        $rcpt = $smtp->send("RCPT TO:<$to>");
        $smtp->quit();
        return ['code' => (int) $rcpt['code'], 'text' => (string) $rcpt['text']];
    }

    private function message(string $to, string $subject): string
    {
        return 'From: ' . self::SENDER . "\r\nTo: $to\r\nDate: " . gmdate('D, j M Y H:i:s') . " +0000\r\n"
            . 'Message-ID: <' . bin2hex(random_bytes(8)) . "@sender.mailkern-e2e.example>\r\nSubject: $subject\r\n\r\nA message of our own words.\r\n";
    }
}
