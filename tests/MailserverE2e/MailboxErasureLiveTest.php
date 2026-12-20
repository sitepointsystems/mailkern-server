<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

use Mailkern\MailServer\CurlMailboxData;
use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\SmtpClient;

/**
 * Erasing a mailbox against a real mk-mail (work item #1574, slice S7 of the plan #1546; docs/MAILSERVER.md section 2,
 * "Erasing a mailbox or a tenant"). The messages are our own words, never real mail.
 */
final class MailboxErasureLiveTest extends MailserverLiveCase
{
    private const string SENDER = 'sender@sender.mailkern-e2e.example';

    /**
     * 35. Deliver a message and hold another, erase the mailbox permanently, and let the job ask mk-mail. The erasure is
     * done with its counts, the logins over IMAP, POP3 and JMAP fail, nothing is left under the mailbox's store id, the
     * other mailbox keeps its mail, and the audit holds mailbox.store_erased.
     */
    public function testAnErasedMailboxLeavesNothingOnTheMailServer(): void
    {
        $t = $this->tenantWithMailboxes('erase.mailkern-e2e.example', 'Erase', ['gone', 'kept']);
        [$gone, $kept] = $t['mailboxes'];
        $actor = Actor::system();
        $this->services->useMailboxData(new CurlMailboxData("http://{$this->host}:8025", (string) getenv('MAILSERVER_SERVICE_TOKEN')));
        // before mk-mail asks for it: GTUBE scores above the quarantine score, and no reject score is set
        $this->services->spamPolicyService()->update($actor, $t['tenant'], 0, ['tag' => 5, 'quarantine' => 10, 'reject' => null]);

        $this->deliver(self::SENDER, $gone['address'], $t['store'], $gone['store'], $this->message($gone['address'], 'first'));
        $this->deliver(self::SENDER, $kept['address'], $t['store'], $kept['store'], $this->message($kept['address'], 'kept'));
        // one held message
        $smtp = new SmtpClient($this->host . ':25');
        self::assertSame(250, $smtp->ehlo('sender.mailkern-e2e.example')['code']);
        self::assertSame(250, $smtp->send('MAIL FROM:<' . self::SENDER . '>')['code']);
        self::assertSame(250, $smtp->send("RCPT TO:<{$gone['address']}>")['code']);
        $gtube = 'XJS*C4JDBQADN1.NSBN3*2IDNEN*' . 'GTUBE-STANDARD-ANTI-UBE-TEST-EMAIL*C.34X';
        $data = $smtp->data($this->message($gone['address'], 'held', $gtube));
        self::assertSame(250, $data['code'], $data['text']);
        $smtp->quit();
        $tenantDir = "{$this->store}/tenants/{$t['store']}";
        $this->waitFor(fn (): bool => $this->filesUnder("$tenantDir/quarantine") !== [], 'the held message in the store');
        self::assertNotSame([], $this->leftUnder($tenantDir, $gone['store']));

        // the permanent erase, as the API does it
        $mailboxId = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', [$gone['address']]);
        $mailboxes = $this->services->mailboxService();
        $mailboxes->delete($actor, $t['tenant'], $mailboxId);
        $preview = $mailboxes->previewHardDelete($actor, $t['tenant'], $mailboxId);
        $mailboxes->hardDelete($actor, $t['tenant'], $mailboxId, (string) $preview['confirm_token']);
        $row = fn (): ?array => $this->db->row('SELECT done_at, counts, last_error FROM mail_store_erasures WHERE mailbox_store_id = ?', [$gone['store']]);
        self::assertNotNull($row(), 'the erasure was written with the erase');

        // the job asks mk-mail until it says erased
        $erasures = $this->services->mailStoreErasures();
        $this->waitFor(function () use ($erasures, $row): bool {
            $erasures->runDue();
            $this->db->execute('UPDATE mail_store_erasures SET next_attempt_at = ? WHERE done_at IS NULL', [$this->db->now()]);
            return ($row()['done_at'] ?? null) !== null;
        }, 'the erasure to be done', 60);
        $counts = json_decode((string) $row()['counts'], true);
        self::assertIsArray($counts);
        self::assertGreaterThanOrEqual(1, $counts['messages'] ?? 0, json_encode($counts) ?: '');
        self::assertGreaterThanOrEqual(1, $counts['quarantined'] ?? 0, json_encode($counts) ?: '');

        // nothing is left under its id; the other mailbox keeps its mail
        self::assertSame([], $this->leftUnder($tenantDir, $gone['store']));
        self::assertSame([], $this->filesUnder("$tenantDir/quarantine"), 'its held message is gone too');
        self::assertCount(1, $this->storedMessages($t['store'], $kept['store']));

        // its logins fail, once mk-mail's cached answers have run out
        $this->waitFor(function () use ($gone): bool {
            $imap = $this->imap();
            $status = $imap->login($gone['address'], $gone['password'])['status'];
            $imap->logout();
            return $status === 'NO';
        }, 'the IMAP login to fail', 120);
        $pop = $this->pop3();
        $pop->command('USER ' . $gone['address']);
        self::assertStringStartsWith('-ERR', $pop->command('PASS ' . $gone['password']));
        $pop->quit();
        self::assertSame(401, $this->jmap($gone['address'], $gone['password'])->request('GET', '/.well-known/jmap')['status']);
        self::assertSame(200, $this->jmap($kept['address'], $kept['password'])->request('GET', '/.well-known/jmap')['status']);

        // the audit says so, without the address
        $audit = $this->db->row("SELECT target_public_id, detail FROM audit_events WHERE action = 'mailbox.store_erased'");
        self::assertNotNull($audit);
        self::assertSame($mailboxId, $audit['target_public_id']);
        self::assertStringNotContainsString($gone['address'], (string) $audit['detail']);
    }

    private function message(string $to, string $subject, string $body = 'A message of our own words.'): string
    {
        return 'From: ' . self::SENDER . "\r\nTo: $to\r\nDate: " . gmdate('D, j M Y H:i:s') . " +0000\r\n"
            . 'Message-ID: <' . bin2hex(random_bytes(8)) . "@sender.mailkern-e2e.example>\r\nSubject: $subject\r\n\r\n$body\r\n";
    }

    /** Every file under the tenant's directory whose path names the mailbox's store id. @return list<string> */
    private function leftUnder(string $tenantDir, string $mailboxStore): array
    {
        $erased = "/erased/$mailboxStore.json";
        return array_values(array_filter($this->filesUnder($tenantDir), static fn (string $f): bool => str_contains($f, $mailboxStore) && !str_ends_with($f, $erased)));
    }
}
