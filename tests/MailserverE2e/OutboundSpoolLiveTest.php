<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Tests\Support\SmtpClient;

/**
 * The outbound spool while the control plane is down (#1553, slice S5; docs/MAILSERVER.md section 1, "The outbound
 * spool"), against a real mk-mail: the internal API is stopped for the submission, so the hand-over gets no answer.
 * A mailbox that logged in before gets 250 and its message waits in mk-mail's spool; once the API is back the worker
 * hands it over under the same trace id. What the control plane refuses then is not sent, and the sender gets a
 * "Not sent" report in their own Inbox.
 */
final class OutboundSpoolLiveTest extends MailserverLiveCase
{
    use SendingFixtures;

    private const string ELSEWHERE = 'friend@elsewhere.mailkern-e2e.example';

    private int $sequence = 0;

    protected function operatorActor(): Actor
    {
        $user = $this->services->userService()->create(Actor::system(), ['email' => 'op' . (++$this->sequence) . '@example.com', 'name' => 'Operator', 'password' => 'mailkern-e2e-' . bin2hex(random_bytes(8)), 'is_operator' => true]);
        return $this->services->sessionAuth()->actorFor($user, '10.0.0.1');
    }

    /** A tenant that can send from $domain, with one mailbox on it. @return array{store: string, address: string, password: string, mailbox: string} */
    private function sender(string $domain, string $name): array
    {
        $tenant = $this->services->tenantService()->create(Actor::system(), ['name' => $name]);
        $this->readyToSend($tenant, $domain);
        $t = $this->tenantWithMailboxes($domain, $name, ['one']);
        $one = $t['mailboxes'][0];
        return ['store' => $t['store'], 'address' => $one['address'], 'password' => $one['password'], 'mailbox' => $one['store']];
    }

    /** A session on 587, logged in as the mailbox while the control plane answers (so the login is cached). */
    private function loggedIn(string $address, string $password): SmtpClient
    {
        $smtp = new SmtpClient($this->host . ':587');
        self::assertSame(220, $smtp->greeting['code'], $smtp->greeting['text']);
        self::assertSame(250, $smtp->ehlo()['code']);
        self::assertSame(220, $smtp->startTls()['code']);
        $smtp->ehlo();
        $auth = $smtp->authPlain($address, $password);
        self::assertSame(235, $auth['code'], $auth['text']);
        return $smtp;
    }

    /** Submits a message to an outside address while the API is stopped; returns its trace id from the 250. */
    private function submitWhileDown(SmtpClient $smtp, string $from, string $subject, ?callable $whileDown = null): string
    {
        self::stopApi();
        try {
            self::assertSame(250, $smtp->send("MAIL FROM:<$from>")['code']);
            $rcpt = $smtp->send('RCPT TO:<' . self::ELSEWHERE . '>');
            self::assertSame(250, $rcpt['code'], $rcpt['text']);
            $r = $smtp->data("From: <$from>\r\nTo: <" . self::ELSEWHERE . ">\r\nDate: " . gmdate('D, j M Y H:i:s') . " +0000\r\n"
                . 'Message-ID: <' . bin2hex(random_bytes(8)) . "@spool.mailkern-e2e.example>\r\nSubject: $subject\r\n\r\nSent while the control plane was away.\r\n");
            self::assertSame(250, $r['code'], $r['text']);
            self::assertSame(1, preg_match('/^2\.0\.0 Queued; it is sent when the sending service answers; queued as (tr_[A-Z2-7]{26}\.\d+)$/', $r['text'], $m), $r['text']);
            self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM messages'), 'nothing reached the control plane while it was down');
            if ($whileDown !== null) {
                $whileDown();
            }
        } finally {
            self::startApi();
        }
        return $m[1];
    }

    /**
     * 39. S5 (1) and (2): the client gets 250 while the control plane is down. Once it answers, the message is stored
     * once under the trace id the client was told, with the spooled time in the ledger, and the fake SES gets it once.
     */
    public function testAMailboxSubmissionWaitsInTheSpoolAndIsSentOnceWhenTheControlPlaneIsBack(): void
    {
        $s = $this->sender('spool-out-published.mailkern-e2e.example', 'Spool out'); // "published": the scripted DNS verifies it
        $smtp = $this->loggedIn($s['address'], $s['password']);
        $trace = $this->submitWhileDown($smtp, $s['address'], 'Through the spool');
        $smtp->quit();

        try {
            $this->waitFor(fn (): bool => (int) $this->db->value('SELECT COUNT(*) FROM messages') > 0, 'the spooled message handed over', 60);
        } catch (\PHPUnit\Framework\AssertionFailedError $e) {
            // say why: the trace's outbound events and any report the sender got
            $events = $this->db->rows("SELECT event, data FROM mail_trace_events WHERE trace_id = ? AND event LIKE 'outbound%' ORDER BY seq", [$trace]);
            $reports = array_map(static fn (string $p): string => (string) file_get_contents($p), $this->storedMessages($s['store'], $s['mailbox']));
            self::fail($e->getMessage() . "\nTrace: " . json_encode($events) . "\nReports: " . implode("\n----\n", $reports));
        }
        $bodyId = (int) $this->db->value('SELECT id FROM message_bodies WHERE idempotency_key = ?', ['mk-mail:' . $trace]);
        self::assertGreaterThan(0, $bodyId, 'stored under the trace id the client was told');
        $rows = $this->db->rows('SELECT id, state, subject FROM messages');
        self::assertCount(1, $rows);
        self::assertSame(['queued', 'Through the spool'], [(string) $rows[0]['state'], (string) $rows[0]['subject']]);
        $detail = json_decode((string) $this->db->value("SELECT detail FROM delivery_events WHERE message_id = ? AND type = 'queued'", [$rows[0]['id']]), true);
        self::assertIsArray($detail);
        self::assertMatchesRegularExpression('/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/', (string) ($detail['spooled_at'] ?? ''), 'the ledger records when the mailbox submitted it');

        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(1));
        $this->runDelivery();
        self::assertCount(1, $this->aws->calls, 'the fake SES got the message once');
        self::assertSame([self::ELSEWHERE], $this->aws->calls[0]['args']['Destination']['ToAddresses']);
        // a few more seconds: the worker removed the entry and hands nothing over again
        usleep(3_000_000);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM messages'));
    }

    /**
     * 40. S5 (3): a mailbox paused for sending while its message waited is refused at hand-over. Nothing goes out, and
     * the sender gets exactly one "Not sent" report in their Inbox.
     */
    public function testAMailboxPausedMeanwhileGetsANotSentReportAndNothingGoesOut(): void
    {
        $s = $this->sender('spool-paused-published.mailkern-e2e.example', 'Spool paused'); // verified, so the pause is the only refusal
        $before = count($this->storedMessages($s['store'], $s['mailbox']));
        $smtp = $this->loggedIn($s['address'], $s['password']);
        $this->submitWhileDown($smtp, $s['address'], 'Paused meanwhile', function () use ($s): void {
            $this->db->execute(
                'UPDATE mailboxes SET sending_paused_at = ?, sending_paused_reason = ?, version = version + 1 WHERE address = ?',
                [$this->db->now(), 'paused by a test', $s['address']],
            );
        });
        $smtp->quit();

        $this->waitFor(fn (): bool => count($this->storedMessages($s['store'], $s['mailbox'])) > $before, 'the "Not sent" report in the Inbox', 60);
        usleep(3_000_000); // no second report comes
        $stored = $this->storedMessages($s['store'], $s['mailbox']);
        self::assertCount($before + 1, $stored);
        $report = '';
        foreach ($stored as $path) {
            $text = (string) file_get_contents($path);
            if (str_contains($text, 'Not sent')) {
                $report = $text;
            }
        }
        self::assertNotSame('', $report, 'the report says "Not sent"');
        self::assertStringContainsString('multipart/report', $report);
        self::assertStringContainsString('paused for sending', str_replace("=\n", '', str_replace("\r\n", "\n", $report)), 'refused because of the pause, not anything else');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM messages'), 'nothing was sent');
    }
}
