<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

use Mailkern\MailServer\CurlHeldMail;
use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\SmtpClient;

/**
 * Allow and block lists and the quarantine against a real mk-mail (M1.11 part 3, work item #529; docs/MAILSERVER.md
 * section 8, test 23). The rules are made through the service before mk-mail first asks about the mailbox (it keeps
 * an answer for 60 s). The held message reaches the quarantine list through the trace mk-mail ships (a segment closes
 * within 30 s), and the release goes through mk-mail's internal API on 8025.
 */
final class SenderRulesLiveTest extends MailserverLiveCase
{
    private const string SENDER = 'sender@sender.mailkern-e2e.example';

    /** Scores 5 points (an executable attachment) and nothing else. */
    private function exeMessage(string $to): string
    {
        return 'From: ' . self::SENDER . "\r\nTo: $to\r\nDate: " . gmdate('D, j M Y H:i:s') . " +0000\r\n"
            . 'Message-ID: <' . bin2hex(random_bytes(8)) . "@sender.mailkern-e2e.example>\r\nSubject: the invoice\r\n"
            . "MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n"
            . "--b\r\nContent-Type: text/plain\r\n\r\nSee the file.\r\n--b\r\nContent-Type: application/octet-stream\r\n"
            . "Content-Disposition: attachment; filename=\"invoice.exe\"\r\n\r\nx\r\n--b--\r\n";
    }

    private function gtubeMessage(string $to): string
    {
        // built from two parts, so this file holds no string a scanner reading it would score
        $gtube = 'XJS*C4JDBQADN1.NSBN3*2IDNEN*' . 'GTUBE-STANDARD-ANTI-UBE-TEST-EMAIL*C.34X';
        return 'From: ' . self::SENDER . "\r\nTo: $to\r\nDate: " . gmdate('D, j M Y H:i:s') . " +0000\r\n"
            . 'Message-ID: <' . bin2hex(random_bytes(8)) . "@sender.mailkern-e2e.example>\r\nSubject: held\r\n\r\n$gtube\r\n";
    }

    /** @return array{code: int, text: string} the answer to DATA */
    private function send(string $to, string $message): array
    {
        $smtp = new SmtpClient($this->host . ':25');
        self::assertSame(250, $smtp->ehlo('sender.mailkern-e2e.example')['code']);
        self::assertSame(250, $smtp->send('MAIL FROM:<' . self::SENDER . '>')['code']);
        $r = $smtp->send("RCPT TO:<$to>");
        self::assertSame(250, $r['code'], $r['text']);
        $data = $smtp->data($message);
        $smtp->quit();
        return $data;
    }

    /**
     * 23. An allowed sender's message goes to the Inbox above the reject score, but GTUBE from it is still refused; a
     * blocked domain's message is refused; a held message shows in the quarantine list and a release puts it in the
     * Inbox with a released trace event, and allows its sender; a delete removes a held one from the store.
     */
    public function testAllowBlockAndTheQuarantineRelease(): void
    {
        $t = $this->tenantWithMailboxes('lists.mailkern-e2e.example', 'Lists', ['allowed', 'blocked', 'held']);
        [$allowed, $blocked, $held] = $t['mailboxes'];
        $ids = array_map(fn (array $m): string => (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', [$m['address']]), $t['mailboxes']);
        $actor = Actor::system();
        // tag from 1, quarantine from 2, reject from 3: the executable attachment's 5 points are refused
        $this->services->spamPolicyService()->update($actor, $t['tenant'], 0, ['tag' => 1, 'quarantine' => 2, 'reject' => 3]);
        $rules = $this->services->senderRuleService();
        $rules->create($actor, $t['tenant'], ['sender' => self::SENDER, 'action' => 'allow', 'mailbox_id' => $ids[0]]);
        $rules->create($actor, $t['tenant'], ['sender' => 'mailkern-e2e.example', 'action' => 'block', 'mailbox_id' => $ids[1]]);

        // allowed: in the Inbox, not marked as spam
        $r = $this->send($allowed['address'], $this->exeMessage($allowed['address']));
        self::assertSame(250, $r['code'], $r['text']);
        $this->waitFor(fn (): bool => $this->storedMessages($t['store'], $allowed['store']) !== [], 'the allowed message in the store');
        self::assertSame(1, preg_match('/^X-Mailkern-Spam: no, score=(\d+\.\d)\r$/m', (string) file_get_contents($this->storedMessages($t['store'], $allowed['store'])[0]), $m));
        self::assertGreaterThanOrEqual(3.0, (float) $m[1], 'above the reject score, and taken');
        // GTUBE from the allowed sender: the policy still refuses it
        $r = $this->send($allowed['address'], $this->gtubeMessage($allowed['address']));
        self::assertSame(550, $r['code'], $r['text']);
        self::assertStringContainsString('as spam', $r['text']);

        // blocked (the domain names its subdomains): refused, nothing kept
        $r = $this->send($blocked['address'], "From: " . self::SENDER . "\r\nSubject: hello\r\n\r\nHi.\r\n");
        self::assertSame(550, $r['code'], $r['text']);
        self::assertStringContainsString('blocked', $r['text']);
        self::assertSame([], $this->storedMessages($t['store'], $blocked['store']));

        // held: two messages in the quarantine, which the trace brings into the list
        $this->services->spamPolicyService()->update($actor, $t['tenant'], 1, ['tag' => 5, 'quarantine' => 10, 'reject' => null]);
        // mk-mail may keep the old policy for 60 s: the held mailbox was never asked about, so it gets the new one
        self::assertSame(250, ($r = $this->send($held['address'], $this->gtubeMessage($held['address'])))['code'], $r['text']);
        self::assertSame(250, ($r = $this->send($held['address'], $this->gtubeMessage($held['address'])))['code'], $r['text']);
        $quarantine = "{$this->store}/tenants/{$t['store']}/quarantine";
        $this->waitFor(fn (): bool => count($this->filesUnder($quarantine)) === 2, 'two held messages in the store');
        $tenantId = (int) $this->db->value('SELECT id FROM tenants WHERE public_id = ?', [$t['tenant']]);
        $this->waitFor(fn (): bool => (int) $this->db->value("SELECT COUNT(*) FROM mail_quarantine WHERE tenant_id = ? AND state = 'held'", [$tenantId]) === 2, 'the quarantine list, from the shipped trace', 60);
        $list = $this->services->quarantineService()->list($actor, $t['tenant'], null, 'held', 10, null);
        self::assertSame([self::SENDER, self::SENDER], array_column($list->items, 'sender'));
        [$second, $first] = $list->items;

        $token = (string) getenv('MAILSERVER_SERVICE_TOKEN');
        $this->services->useHeldMail(new CurlHeldMail("http://{$this->host}:8025", $token));
        $released = $this->services->quarantineService()->release($actor, $t['tenant'], (string) $first['id'], ['allow_sender' => true]);
        self::assertSame('released', $released['held_message']['state']);
        self::assertNotNull($released['sender_rule_id']);
        self::assertCount(1, $this->filesUnder($quarantine));
        $inbox = $this->storedMessages($t['store'], $held['store']);
        self::assertCount(1, $inbox);
        self::assertStringContainsString('GTUBE-STANDARD', (string) file_get_contents($inbox[0]));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM mail_trace_events WHERE tenant_id = ? AND trace_id = ? AND event = 'released'", [$tenantId, $first['trace_id']]));
        // the wrong token is refused by mk-mail
        $wrong = new CurlHeldMail("http://{$this->host}:8025", $token . 'x');
        self::assertSame(401, $wrong->post('delete', ['tenant' => $t['store'], 'mailbox' => $held['store'], 'blob' => str_repeat('0', 32)])['status']);

        $this->services->quarantineService()->delete($actor, $t['tenant'], (string) $second['id']);
        self::assertSame([], $this->filesUnder($quarantine));
        self::assertSame('deleted', $this->db->value('SELECT state FROM mail_quarantine WHERE public_id = ?', [$second['id']]));
        self::assertCount(1, $this->storedMessages($t['store'], $held['store']));
    }

    /**
     * 24. M6.4: the quarantine digest against a real mk-mail. A held message's digest goes into its mailbox's Inbox through
     * the internal API (mk-mail checks its form), once: a repeated call after a lost answer adds no second copy.
     */
    public function testTheQuarantineDigestLandsInTheInbox(): void
    {
        $t = $this->tenantWithMailboxes('digest.mailkern-e2e.example', 'Digest', ['held']);
        [$held] = $t['mailboxes'];
        $actor = Actor::system();
        $this->services->spamPolicyService()->update($actor, $t['tenant'], 0, ['tag' => 5, 'quarantine' => 10, 'reject' => null, 'quarantine_digest' => 'daily']);
        self::assertSame(250, ($r = $this->send($held['address'], $this->gtubeMessage($held['address'])))['code'], $r['text']);
        $tenantId = (int) $this->db->value('SELECT id FROM tenants WHERE public_id = ?', [$t['tenant']]);
        $this->waitFor(fn (): bool => (int) $this->db->value("SELECT COUNT(*) FROM mail_quarantine WHERE tenant_id = ? AND state = 'held'", [$tenantId]) === 1, 'the quarantine list, from the shipped trace', 60);
        // held yesterday, so today's run decides yesterday's digest
        $this->db->execute('UPDATE mail_quarantine SET held_at = held_at - INTERVAL 1 DAY WHERE tenant_id = ?', [$tenantId]);
        self::assertSame([], $this->storedMessages($t['store'], $held['store']));

        $this->services->useHeldMail(new CurlHeldMail("http://{$this->host}:8025", (string) getenv('MAILSERVER_SERVICE_TOKEN')));
        $now = new \DateTimeImmutable('now', new \DateTimeZone('UTC'));
        self::assertSame(['sent' => 1, 'skipped' => 0, 'waiting' => 0], $this->services->quarantineDigestService()->run($now));
        $inbox = $this->storedMessages($t['store'], $held['store']);
        self::assertCount(1, $inbox);
        $digest = (string) file_get_contents($inbox[0]);
        self::assertStringContainsString("\r\nAuto-Submitted: auto-generated\r\n", $digest);
        self::assertStringContainsString("Subject: 1 message held in quarantine for {$held['address']} on ", $digest);
        self::assertStringContainsString('   Subject: held', $digest, 'the subject from mk-mail\'s header summary');
        self::assertStringContainsString("   From: " . self::SENDER . "\r\n", $digest, 'the From address, the same as the envelope sender, once');
        self::assertStringNotContainsString('GTUBE', $digest, 'never the body');
        self::assertSame('sent', $this->db->value('SELECT state FROM mail_quarantine_digests WHERE tenant_id = ?', [$tenantId]));

        // a run that died before its row: mk-mail recognises the digest, and the Inbox keeps one copy
        $this->db->execute('DELETE FROM mail_quarantine_digests WHERE tenant_id = ?', [$tenantId]);
        self::assertSame(['sent' => 1, 'skipped' => 0, 'waiting' => 0], $this->services->quarantineDigestService()->run($now));
        self::assertCount(1, $this->storedMessages($t['store'], $held['store']));
    }
}
