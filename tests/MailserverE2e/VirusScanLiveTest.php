<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

use Mailkern\MailServer\CurlHeldMail;
use Mailkern\Tenancy\Actor;
use Mailkern\Testing\ClamavImageCheck;
use Mailkern\Tests\Support\JmapClient;
use Mailkern\Tests\Support\SmtpClient;

/**
 * Virus scanning of mail received on port 25 and of mail sent on submission and JMAP, against a real mk-mail and a real
 * clamd (docs/VIRUS-SCANNING.md section 11, the e2e cases 1 to 9). clamav-e2e knows one signature, the hash of the
 * EICAR test file, which is only ever built in memory. Each tenant's policy is set before mk-mail first asks about its
 * mailbox (it keeps an answer for 60 s), and each test has domains of its own.
 */
final class VirusScanLiveTest extends MailserverLiveCase
{
    private const string FOUND = ClamavImageCheck::TEST_SIGNATURE;

    /** @param array<string, string> $policy @return array{tenant: string, store: string, mailboxes: list<array{address: string, password: string, store: string}>} */
    private function scanTenant(string $name, array $policy = []): array
    {
        $t = $this->tenantWithMailboxes("$name.mailkern-e2e.example", "Scan $name", ['one']);
        if ($policy !== []) {
            $this->services->spamPolicyService()->update(Actor::system(), $t['tenant'], 0, $policy);
        }
        return $t;
    }

    /** A message with one attachment, or none. */
    private static function message(string $to, ?string $attachment = null, string $file = 'note.txt', string $first = '', string $from = 'sender@sender.mailkern-e2e.example'): string
    {
        $head = $first . "From: $from\r\nTo: $to\r\nDate: " . gmdate('D, d M Y H:i:s') . " +0000\r\n"
            . 'Message-ID: <' . bin2hex(random_bytes(8)) . "@sender.mailkern-e2e.example>\r\nSubject: scan\r\nMIME-Version: 1.0\r\n";
        if ($attachment === null) {
            return $head . "Content-Type: text/plain; charset=utf-8\r\n\r\nHello.\r\n";
        }
        return $head . "Content-Type: multipart/mixed; boundary=\"scan\"\r\n\r\n--scan\r\nContent-Type: text/plain\r\n\r\nSee the file.\r\n"
            . "--scan\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=\"$file\"\r\n"
            . "Content-Transfer-Encoding: base64\r\n\r\n" . chunk_split(base64_encode($attachment)) . "--scan--\r\n";
    }

    /** A zip archive with one deflated file, made here: the test image has no zip extension. */
    private static function zip(string $name, string $bytes): string
    {
        $packed = (string) gzdeflate($bytes);
        $fields = pack('vvvvvVVVvv', 20, 0, 8, 0, 0x5c21, crc32($bytes), strlen($packed), strlen($bytes), strlen($name), 0);
        $local = "PK\x03\x04" . $fields . $name . $packed;
        $central = "PK\x01\x02" . pack('v', 20) . $fields . pack('vvvVV', 0, 0, 0, 0, 0) . $name;
        return $local . $central . "PK\x05\x06" . pack('vvvvVVv', 0, 0, 1, 1, strlen($central), strlen($local), 0);
    }

    /** @param list<string> $to @return array{code: int, text: string} the answer to DATA */
    private function send(array $to, string $message): array
    {
        $smtp = new SmtpClient($this->host . ':25');
        self::assertSame(250, $smtp->ehlo('sender.mailkern-e2e.example')['code']);
        self::assertSame(250, $smtp->send('MAIL FROM:<sender@sender.mailkern-e2e.example>')['code']);
        foreach ($to as $rcpt) {
            $r = $smtp->send("RCPT TO:<$rcpt>");
            self::assertSame(250, $r['code'], $r['text']);
        }
        $data = $smtp->data($message);
        $smtp->quit();
        return $data;
    }

    /** @param array{tenant: string, store: string, mailboxes: list<array{address: string, password: string, store: string}>} $t @return list<string> */
    private function stored(array $t): array
    {
        return $this->storedMessages($t['store'], $t['mailboxes'][0]['store']);
    }

    /** @param array{tenant: string, store: string, mailboxes: list<array{address: string, password: string, store: string}>} $t @return list<string> */
    private function held(array $t): array
    {
        return $this->filesUnder("{$this->store}/tenants/{$t['store']}/quarantine");
    }

    /** The X-Mailkern-Virus values of a stored copy. @return list<string> */
    private static function virusFields(string $path): array
    {
        $fields = array_filter(self::headers((string) file_get_contents($path)), static fn (array $f): bool => $f[0] === 'x-mailkern-virus');
        return array_values(array_column($fields, 1));
    }

    /** @param array{tenant: string, store: string, mailboxes: list<array{address: string, password: string, store: string}>} $t the data of the tenant's newest event of this name, null when it has none */
    private function event(array $t, string $event): ?array
    {
        $data = $this->db->value('SELECT e.data FROM mail_trace_events e JOIN tenants t ON t.id = e.tenant_id WHERE t.public_id = ? AND e.event = ? ORDER BY e.at DESC, e.seq DESC LIMIT 1', [$t['tenant'], $event]);
        return $data === null ? null : (array) json_decode((string) $data, true);
    }

    /** @param array{tenant: string, store: string, mailboxes: list<array{address: string, password: string, store: string}>} $t */
    private function waitForEvent(array $t, string $event): array
    {
        $this->waitFor(fn (): bool => $this->event($t, $event) !== null, "the $event event in the trace", 60);
        return $this->event($t, $event) ?? [];
    }

    /** What clamd answers to one command, or null when it does not listen. */
    private static function clamd(string $command): ?string
    {
        $socket = @stream_socket_client('tcp://' . getenv('MAILKERN_MAIL_E2E_CLAMAV'), $errno, $error, 2);
        if ($socket === false) {
            return null;
        }
        stream_set_timeout($socket, 5);
        fwrite($socket, "z$command\0");
        $answer = (string) stream_get_contents($socket);
        fclose($socket);
        return trim($answer, "\0");
    }

    /**
     * 28. Cases 1 and 3: refused with the name, nothing stored, and the trace says why.
     */
    public function testAVirusIsRefused(): void
    {
        $t = $this->scanTenant('scan-reject');
        $to = $t['mailboxes'][0]['address'];
        foreach ([
            'as an attachment' => self::message($to, ClamavImageCheck::eicar()),
            'in a zip' => self::message($to, self::zip('note.txt', ClamavImageCheck::eicar()), 'notes.zip'),
            // clamd tells a mail by its first bytes: one it does not know must not hide the attachment
            'after a field of no known name' => self::message($to, ClamavImageCheck::eicar(), first: "Zz-Unknown: 1\r\n"),
        ] as $name => $message) {
            $r = $this->send([$to], $message);
            self::assertSame(550, $r['code'], "$name: {$r['text']}");
            self::assertStringContainsString('5.7.1', $r['text'], $name);
            self::assertStringContainsString('it contains a virus (' . self::FOUND . ')', $r['text'], $name);
        }
        $scan = $this->waitForEvent($t, 'virus_verdict');
        self::assertSame(['clamav', 'clamav 1.5.5', 'infected', [self::FOUND], 'reject', 'inbound'], [$scan['scanner'], $scan['engine'], $scan['result'], $scan['names'], $scan['outcome'], $scan['direction']]);
        self::assertSame(550, $this->waitForEvent($t, 'rejected')['code']);
        self::assertSame([[], []], [$this->stored($t), $this->held($t)]);
    }

    /**
     * 29. Case 2: held, listed with its reason, and released into the Inbox with the field that says so.
     */
    public function testAVirusIsHeldAndCanBeReleased(): void
    {
        $t = $this->scanTenant('scan-hold', ['virus_action' => 'quarantine']);
        $one = $t['mailboxes'][0];
        $r = $this->send([$one['address']], self::message($one['address'], ClamavImageCheck::eicar()));
        self::assertSame(250, $r['code'], $r['text']);
        $this->waitFor(fn (): bool => $this->held($t) !== [], 'the held message in the quarantine');
        self::assertSame([], $this->stored($t));
        $event = $this->waitForEvent($t, 'quarantined');
        self::assertSame(['virus', [self::FOUND], 'quarantine'], [$event['reason'], $event['names'], $event['verdict']]);

        $id = $this->db->value("SELECT q.public_id FROM mail_quarantine q JOIN tenants t ON t.id = q.tenant_id WHERE t.public_id = ? AND q.state = 'held'", [$t['tenant']]);
        self::assertIsString($id, 'the quarantine list');
        $this->services->useHeldMail(new CurlHeldMail("http://{$this->host}:8025", (string) getenv('MAILSERVER_SERVICE_TOKEN')));
        // V5: listed as held for a virus, with the name; released only with the second confirmation (D25)
        $listed = $this->services->quarantineService()->get(Actor::system(), $t['tenant'], $id);
        self::assertSame(['virus', [self::FOUND]], [$listed['reason'], $listed['virus_names']]);
        try {
            $this->services->quarantineService()->release(Actor::system(), $t['tenant'], $id, []);
            self::fail('A virus hold was released without the second confirmation.');
        } catch (\Mailkern\Kernel\Failure $refused) {
            self::assertSame(409, $refused->status);
        }
        $released = $this->services->quarantineService()->release(Actor::system(), $t['tenant'], $id, ['confirm_virus' => true]);
        self::assertSame('released', $released['held_message']['state']);
        self::assertCount(1, $this->stored($t));
        $imap = $this->imap();
        self::assertSame('OK', $imap->login($one['address'], $one['password'])['status']);
        $message = $this->imapOnlyMessage($imap)['bytes'];
        $imap->logout();
        self::assertContains(['x-mailkern-virus', 'infected (' . self::FOUND . ')'], self::headers($message));
    }

    /**
     * 30. Cases 4 and 6: a clean message says so once, whatever its sender wrote there.
     */
    public function testACleanMessageIsDeliveredWithTheScansOwnField(): void
    {
        $t = $this->scanTenant('scan-clean');
        $to = $t['mailboxes'][0]['address'];
        $r = $this->send([$to], self::message($to, first: "X-Mailkern-Virus: clean (forged)\r\n"));
        self::assertSame(250, $r['code'], $r['text']);
        $this->waitFor(fn (): bool => $this->stored($t) !== [], 'the message in the store');
        $path = $this->stored($t)[0];
        self::assertSame(['clean (clamav 1.5.5)'], self::virusFields($path));
        self::assertStringNotContainsString('forged', (string) file_get_contents($path));
        $scan = $this->waitForEvent($t, 'virus_verdict');
        self::assertSame(['clean', 'accept'], [$scan['result'], $scan['outcome']]);
        self::assertArrayNotHasKey('names', $scan);
    }

    /**
     * 31. Case 5: one answer for two tenants, so the one that refuses gets its copy held as well.
     */
    public function testTwoTenantsWithDifferentPolicies(): void
    {
        $refuses = $this->scanTenant('scan-mixed-reject');
        $holds = $this->scanTenant('scan-mixed-hold', ['virus_action' => 'quarantine']);
        $a = $refuses['mailboxes'][0]['address'];
        $r = $this->send([$a, $holds['mailboxes'][0]['address']], self::message($a, ClamavImageCheck::eicar()));
        self::assertSame(250, $r['code'], $r['text']);
        $this->waitFor(fn (): bool => $this->held($refuses) !== [] && $this->held($holds) !== [], 'both copies in quarantine');
        self::assertSame([[], []], [$this->stored($refuses), $this->stored($holds)]);
        foreach ([$refuses, $holds] as $t) {
            $scan = $this->waitForEvent($t, 'virus_verdict');
            self::assertSame(['quarantine', true], [$scan['outcome'], $scan['mixed_policies'] ?? null]);
            self::assertSame('virus', $this->waitForEvent($t, 'quarantined')['reason']);
        }
    }

    /**
     * 34. Case 8 (V4): a mailbox that sends a virus is refused on 587, to an address elsewhere and to one here, and on
     * JMAP's EmailSubmission. Nothing is handed to the sending path or stored, the sender's tenant's trace says why,
     * and the mailbox's send usage counts each; nothing pauses its sending (D19).
     */
    public function testASentVirusIsNotSent(): void
    {
        $t = $this->tenantWithMailboxes('scan-sent.mailkern-e2e.example', 'Scan sent', ['one', 'two']);
        [$one, $two] = $t['mailboxes'];
        $smtp = new SmtpClient($this->host . ':587');
        self::assertSame(250, $smtp->ehlo()['code']);
        self::assertSame(220, $smtp->startTls()['code']);
        $smtp->ehlo();
        $auth = $smtp->authPlain($one['address'], $one['password']);
        self::assertSame(235, $auth['code'], $auth['text']);
        foreach (['elsewhere' => 'friend@elsewhere.mailkern-e2e.example', 'here' => $two['address']] as $name => $to) {
            self::assertSame(250, $smtp->send("MAIL FROM:<{$one['address']}>")['code'], $name);
            self::assertSame(250, $smtp->send("RCPT TO:<$to>")['code'], $name);
            $r = $smtp->data(self::message($to, ClamavImageCheck::eicar(), from: $one['address']));
            self::assertSame(554, $r['code'], "$name: {$r['text']}");
            self::assertStringContainsString('5.7.1 Message not sent: it contains a virus (' . self::FOUND . ') (trace tr_', $r['text'], $name);
        }
        $smtp->quit();

        $jmap = $this->jmap($one['address'], $one['password']);
        $account = JmapClient::accountId($one['store']);
        $up = $jmap->request('POST', "/jmap/upload/$account/", self::message($two['address'], ClamavImageCheck::eicar(), from: $one['address']), 'message/rfc822');
        self::assertSame(201, $up['status'], $up['body']);
        $blob = (string) json_decode($up['body'], true, flags: JSON_THROW_ON_ERROR)['blobId'];
        $boxes = array_column($jmap->call([['Mailbox/get', ['accountId' => $account, 'properties' => ['role']], 'm']])[0][1]['list'], 'id', 'role');
        $imported = $jmap->call([['Email/import', ['accountId' => $account, 'emails' => ['e' => ['blobId' => $blob, 'mailboxIds' => [$boxes['drafts'] ?? $boxes['inbox'] => true]]]], 'i']])[0][1];
        $email = (string) ($imported['created']['e']['id'] ?? self::fail('not imported: ' . json_encode($imported)));
        $using = [...JmapClient::USING, 'urn:ietf:params:jmap:submission'];
        $api = fn (array $calls): array => json_decode($jmap->request('POST', '/jmap/api', json_encode(['using' => $using, 'methodCalls' => $calls], JSON_THROW_ON_ERROR))['body'], true, flags: JSON_THROW_ON_ERROR)['methodResponses'];
        $identity = (string) $api([['Identity/get', ['accountId' => $account], 'g']])[0][1]['list'][0]['id'];
        $set = $api([['EmailSubmission/set', ['accountId' => $account, 'create' => ['s' => ['identityId' => $identity, 'emailId' => $email]]], 's']])[0][1];
        $refused = $set['notCreated']['s'] ?? self::fail('sent: ' . json_encode($set));
        self::assertSame('forbiddenToSend', $refused['type']);
        self::assertStringContainsString('it contains a virus (' . self::FOUND . ')', (string) $refused['description']);

        self::assertSame([], $this->stored(['store' => $t['store'], 'mailboxes' => [$two]]));
        $mailbox = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', [$one['address']]);
        $usage = fn (): array => $this->services->mailboxService()->sendUsage(Actor::system(), $t['tenant'], $mailbox);
        $this->waitFor(static fn (): bool => $usage()['virus_outbound']['count'] === 3, 'three sent viruses counted on the mailbox', 60);
        self::assertSame([self::FOUND], $usage()['virus_outbound']['messages'][0]['names']);
        self::assertFalse($usage()['sending_paused']);
        $scan = $this->waitForEvent($t, 'virus_verdict');
        self::assertSame(['infected', [self::FOUND], 'reject', 'outbound'], [$scan['result'], $scan['names'], $scan['outcome'], $scan['direction']]);
        self::assertSame(554, $this->waitForEvent($t, 'rejected')['code']);
        self::assertNull($this->event($t, 'outbound_handed'), 'handed to the sending path');
    }

    /**
     * 32. Case 9: a tenant that turned scanning off gets its mail as it came.
     */
    public function testATenantWithScanningOff(): void
    {
        $t = $this->scanTenant('scan-off', ['virus_scan' => 'off']);
        $to = $t['mailboxes'][0]['address'];
        $r = $this->send([$to], self::message($to, ClamavImageCheck::eicar()));
        self::assertSame(250, $r['code'], $r['text']);
        $this->waitFor(fn (): bool => $this->stored($t) !== [], 'the message in the store');
        self::assertSame([], self::virusFields($this->stored($t)[0]));
        $this->waitForEvent($t, 'stored');
        self::assertNull($this->event($t, 'virus_verdict'));
    }

    /**
     * 33. Case 7: while the scanner is away a tenant's policy decides, and mail flows again when it is back. clamd is stopped
     * with its own SHUTDOWN command; its container starts it again after 20 seconds (compose.local.yml).
     */
    public function testWhileTheScannerIsAway(): void
    {
        $defers = $this->scanTenant('scan-away-defer');
        $accepts = $this->scanTenant('scan-away-accept', ['virus_unscanned' => 'accept']);
        [$a, $b] = [$defers['mailboxes'][0]['address'], $accepts['mailboxes'][0]['address']];
        self::assertSame('PONG', self::clamd('PING'));
        self::clamd('SHUTDOWN');
        $this->waitFor(static fn (): bool => self::clamd('PING') === null, 'clamd to stop', 10);

        $deferred = $this->send([$a], self::message($a));
        $accepted = $this->send([$b], self::message($b));
        self::assertNull(self::clamd('PING'), 'clamd was away for both');
        self::assertSame(451, $deferred['code'], $deferred['text']);
        self::assertStringContainsString('4.3.0', $deferred['text']);
        self::assertSame(250, $accepted['code'], $accepted['text']);
        $this->waitFor(fn (): bool => $this->stored($accepts) !== [], 'the message in the store');
        self::assertSame(['unscanned (scanner unavailable)'], self::virusFields($this->stored($accepts)[0]));
        self::assertSame([], $this->stored($defers));
        $scan = $this->waitForEvent($defers, 'virus_verdict');
        self::assertSame(['unscanned', 'unavailable', 'defer'], [$scan['result'], $scan['reason'], $scan['outcome']]);

        $this->waitFor(static fn (): bool => self::clamd('PING') === 'PONG', 'clamd to come back', 60);
        $again = $this->send([$a], self::message($a));
        self::assertSame(250, $again['code'], $again['text']);
        $this->waitFor(fn (): bool => $this->stored($defers) !== [], 'the message in the store');
        self::assertSame(['clean (clamav 1.5.5)'], self::virusFields($this->stored($defers)[0]));
    }
}
