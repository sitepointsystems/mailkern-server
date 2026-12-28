<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

use Mailkern\Auth\SessionAuth;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\MailServer\CurlMailServerHealth;
use Mailkern\Tenancy\Actor;

/**
 * The mail trace from end to end (work item #2358; docs/MAILSERVER.md section 8, test 41): mk-mail records a message,
 * ships its journal to the real internal API, and the message is on the tenant's page. Nothing in between is played.
 */
final class MailTraceLiveTest extends MailserverLiveCase
{
    private const string SENDER = 'mailkern-sender@sender.mailkern-e2e.example';
    private const string PASSWORD = 'correct horse battery';

    /**
     * 41. A message goes in on port 25; its trace is on its tenant's page, and on no other tenant's.
     */
    public function testAMessageThatGoesInIsOnTheTracesPage(): void
    {
        $t = $this->tenantWithMailboxes('traces.mailkern-e2e.example', 'Traces', ['mailkern-alice']);
        $other = $this->tenantWithMailboxes('no-traces.mailkern-e2e.example', 'No traces', ['mailkern-bob']);
        [$mb] = $t['mailboxes'];
        $this->deliver(self::SENDER, $mb['address'], $t['store'], $mb['store'], 'From: ' . self::SENDER . "\r\nTo: {$mb['address']}\r\nDate: "
            . gmdate('D, j M Y H:i:s') . " +0000\r\nMessage-ID: <" . bin2hex(random_bytes(8)) . "@sender.mailkern-e2e.example>\r\nSubject: mailkern trace\r\n\r\nHello.\r\n");

        $tenantId = (int) $this->db->value('SELECT id FROM tenants WHERE public_id = ?', [$t['tenant']]);
        // the journal closes a segment after 30 s and sends it within 5; stored is the message's last event
        $this->waitFor(fn (): bool => $this->db->value("SELECT 1 FROM mail_trace_events WHERE tenant_id = ? AND event = 'stored' LIMIT 1", [$tenantId]) !== null, 'the trace in the control plane', 60);

        $session = $this->operatorSession();
        $list = $this->page($session, "/tenants/{$t['tenant']}/mail-traces");
        self::assertSame(200, $list->status, $list->body);
        self::assertSame(1, preg_match_all('/data-row="(tr_[A-Z2-7]{26}\.\d+)"/', $list->body, $rows), 'one message on the page');
        self::assertStringContainsString(self::SENDER, $list->body);
        self::assertStringContainsString($mb['address'], $list->body);

        $trace = $rows[1][0];
        $one = $this->page($session, "/tenants/{$t['tenant']}/mail-traces/$trace");
        self::assertSame(200, $one->status);
        preg_match_all('/data-event="([a-z_]+)"/', $one->body, $events);
        self::assertSame([], array_diff(['connected', 'mail_from', 'rcpt', 'data_received', 'spam_verdict', 'accepted', 'stored'], $events[1]), implode(', ', $events[1]));

        $theirs = $this->page($session, "/tenants/{$other['tenant']}/mail-traces");
        self::assertSame(200, $theirs->status);
        self::assertStringNotContainsString('data-row=', $theirs->body);
        self::assertSame(404, $this->page($session, "/tenants/{$other['tenant']}/mail-traces/$trace")->status);

        // the platform's page reads the real mail server's health: it reports its traces, and none is late
        $this->services->useMailServerHealth(new CurlMailServerHealth("http://{$this->host}:8025"));
        $platform = $this->page($session, '/platform/mail-traces');
        self::assertSame(200, $platform->status);
        self::assertStringContainsString('data-row="' . explode('.', $trace)[0] . '"', $platform->body);
        self::assertStringNotContainsString('data-traces=', $platform->body);
    }

    private function operatorSession(): string
    {
        $user = $this->services->userService()->create(Actor::system(), ['email' => 'operator@example.com', 'name' => 'Olivia Operator', 'password' => self::PASSWORD, 'is_operator' => true]);
        return $this->services->sessionAuth()->signIn($user->email, self::PASSWORD, '192.0.2.4', 'PHPUnit browser')['token'];
    }

    private function page(string $session, string $path): Response
    {
        return $this->services->httpKernel()->handle(new Request('GET', $path, 'e2e-' . bin2hex(random_bytes(4)), ['user-agent' => 'PHPUnit browser', 'host' => 'mailkern.example'], [], '', [SessionAuth::COOKIE => $session], [], '192.0.2.4'));
    }
}
