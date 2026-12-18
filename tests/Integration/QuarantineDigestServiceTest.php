<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Jobs\Tasks\QuarantineDigestTask;
use Mailkern\MailServer\QuarantineDigestService;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeHeldMail;

/**
 * The quarantine digest (M6.4, work item #454): from the quarantine list to one digest per mailbox and period, put into
 * the Inbox through mk-mail's internal API (a fake here: the Go tests hold mk-mail's side), once; the reasons a digest
 * is not delivered; a mail server that is away.
 */
final class QuarantineDigestServiceTest extends AppTestCase
{
    private FakeHeldMail $mail;
    private int $traces = 0;
    /** @var list<string> the digests' messages, as mk-mail got them */
    private array $delivered = [];

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeHeldMail();
        $this->mail->responder = function (string $action, array $ids): array {
            if ($action === 'digest') {
                $this->delivered[] = $ids['message'];
                return ['status' => 200, 'body' => ['folder' => 'f-inbox', 'uid' => count($this->delivered), 'repeated' => false]];
            }
            return ['status' => 200, 'body' => ['subject' => 'Win big at https://prize.example now', 'from' => [['name' => 'Your Bank', 'email' => 'from@sender.example']], 'reply_to' => [], 'to' => [], 'cc' => []]];
        };
        $this->services->useHeldMail($this->mail);
        $this->services->useFeedbackBaseUrl('https://mailkern.example');
    }

    private function service(): QuarantineDigestService
    {
        return $this->services->quarantineDigestService();
    }

    /** A tenant with a mailbox inbox@<domain> and the digest set; returns the tenant and the mailbox's public id. */
    private function setUpTenant(string $name, string $domain, string $digest = 'daily'): array
    {
        $tenant = $this->tenant($name);
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, $domain, Actor::system());
        $directory->addMailbox($tenant, "inbox@$domain", 'mailkern-mailbox-password', Actor::system());
        if ($digest !== 'off') {
            $this->services->spamPolicyService()->update($this->operatorActor(), $tenant->publicId, 0, ['quarantine_digest' => $digest]);
        }
        return [$tenant, (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ["inbox@$domain"])];
    }

    /** A message held for the mailbox at $at, as mk-mail's trace events make it; returns the held message's public id. */
    private function held(Tenant $tenant, string $mailbox, string $at, string $sender = 'pest@sender.example'): string
    {
        $n = ++$this->traces;
        $alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
        $trace = 'tr_' . str_repeat('B', 24) . $alphabet[intdiv($n, 32) % 32] . $alphabet[$n % 32] . '.1';
        $address = (string) $this->db->value('SELECT address FROM mailboxes WHERE public_id = ?', [$mailbox]);
        $store = (string) $this->db->value('SELECT store_id FROM mailboxes WHERE public_id = ?', [$mailbox]);
        $this->services->mailTrace()->ingest([
            (object) ['trace_id' => $trace, 'seq' => 1, 'at' => $at, 'event' => 'mail_from', 'address' => $sender, 'data' => (object) ['code' => 250]],
            (object) ['trace_id' => $trace, 'seq' => 2, 'at' => $at, 'event' => 'rcpt', 'address' => $address, 'data' => (object) ['code' => 250]],
            (object) ['trace_id' => $trace, 'seq' => 3, 'at' => $at, 'event' => 'spam_verdict', 'data' => (object) ['score' => '12.5', 'outcome' => 'quarantine', 'message_id' => "m$n@sender.example"]],
            (object) ['trace_id' => $trace, 'seq' => (1 << 20) + 1, 'at' => $at, 'event' => 'quarantined', 'tenant' => $tenant->publicId,
                'data' => (object) ['mailbox' => $store, 'blob' => str_pad(dechex($n), 32, 'a', STR_PAD_LEFT), 'blob_size' => 321, 'verdict' => 'quarantine']],
        ]);
        return (string) $this->db->value('SELECT public_id FROM mail_quarantine WHERE trace_id = ?', [$trace]);
    }

    private static function at(string $utc): \DateTimeImmutable
    {
        return new \DateTimeImmutable($utc, new \DateTimeZone('UTC'));
    }

    public function testADailyDigestIsDeliveredOnce(): void
    {
        [$tenant, $mailbox] = $this->setUpTenant('Acme', 'lists.example');
        $this->held($tenant, $mailbox, '2026-12-07T10:00:00Z');
        $this->held($tenant, $mailbox, '2026-12-07T23:59:59Z', 'other@sender.example');
        $released = $this->held($tenant, $mailbox, '2026-12-07T12:00:00Z');
        $this->db->execute("UPDATE mail_quarantine SET state = 'released' WHERE public_id = ?", [$released]);
        $this->held($tenant, $mailbox, '2026-12-08T00:30:00Z'); // today: the next digest's

        $count = $this->service()->run(self::at('2026-12-08 01:00:00'));
        self::assertSame(['sent' => 1, 'skipped' => 0, 'waiting' => 0], $count);
        self::assertSame(['headers', 'headers', 'digest'], array_column($this->mail->calls, 0));
        $store = $this->db->row('SELECT t.mail_store_id, m.store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.public_id = ?', [$mailbox]);
        $call = $this->mail->calls[2][1];
        self::assertSame([$store['mail_store_id'], $store['store_id']], [$call['tenant'], $call['mailbox']]);
        self::assertSame(QuarantineDigestService::digestId((string) $store['mail_store_id'], (string) $store['store_id'], 'daily', self::at('2026-12-07')), $call['digest']);

        $msg = $this->delivered[0];
        self::assertStringContainsString("To: <inbox@lists.example>\r\n", $msg);
        self::assertStringContainsString("Subject: 2 messages held in quarantine for inbox@lists.example on 2026-12-07 (UTC)\r\n", $msg);
        self::assertStringContainsString('Held 2026-12-07 10:00 UTC, deleted on 2027-01-06 unless released', $msg);
        self::assertStringContainsString('From: from@sender.example (sent by pest@sender.example)', $msg);
        self::assertStringContainsString('From: from@sender.example (sent by other@sender.example)', $msg);
        self::assertStringContainsString('Subject: Win big at https[:]//prize[.]example now', $msg);
        self::assertStringNotContainsString('Your Bank', $msg, 'no display name');
        self::assertStringContainsString("https://mailkern.example/tenants/{$tenant->publicId}/quarantine?mailbox=$mailbox", $msg);

        $row = $this->db->row('SELECT * FROM mail_quarantine_digests');
        self::assertSame(['daily', '2026-12-07', 2, 2, 'sent', 1], [$row['frequency'], $row['period_start'], (int) $row['held'], (int) $row['listed'], $row['state'], (int) $row['uid']]);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'quarantine_digest.sent'"));
        $detail = (string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'quarantine_digest.sent'");
        self::assertStringNotContainsString('sender.example', $detail, 'the audit trail holds counts only');

        // later runs that day find nothing to do
        $this->mail->calls = [];
        self::assertSame(['sent' => 0, 'skipped' => 0, 'waiting' => 0], $this->service()->run(self::at('2026-12-08 02:00:00')));
        self::assertSame([], $this->mail->calls);
        // the next day, today's message gets its own
        self::assertSame(['sent' => 1, 'skipped' => 0, 'waiting' => 0], $this->service()->run(self::at('2026-12-09 00:10:00')));
        self::assertStringContainsString('1 message held', $this->delivered[1]);
    }

    public function testWeeklyAndTheReasonsForNone(): void
    {
        [$tenant, $mailbox] = $this->setUpTenant('Acme', 'lists.example', 'weekly');
        // the week of Monday 2026-11-30 to Sunday 2026-12-06
        $this->held($tenant, $mailbox, '2026-11-30T00:00:00Z');
        $this->held($tenant, $mailbox, '2026-12-06T23:00:00Z');
        $this->held($tenant, $mailbox, '2026-12-07T08:00:00Z'); // this week's
        [$other, $paused] = $this->setUpTenant('Paused', 'paused.example', 'weekly');
        $this->held($other, $paused, '2026-12-01T08:00:00Z');
        $this->db->execute("UPDATE mailboxes SET state = 'paused' WHERE public_id = ?", [$paused]);
        [$third, $empty] = $this->setUpTenant('Empty', 'empty.example', 'weekly');
        $gone = $this->held($third, $empty, '2026-12-02T08:00:00Z');
        $this->db->execute("UPDATE mail_quarantine SET state = 'expired' WHERE public_id = ?", [$gone]);
        [$off, $offBox] = $this->setUpTenant('Off', 'off.example', 'off');
        $this->held($off, $offBox, '2026-12-02T08:00:00Z');

        $count = $this->service()->run(self::at('2026-12-09 12:00:00'));
        self::assertSame(['sent' => 1, 'skipped' => 2, 'waiting' => 0], $count);
        self::assertCount(1, $this->delivered);
        self::assertStringContainsString('in the week of 2026-11-30 to 2026-12-06 (UTC)', $this->delivered[0]);
        self::assertStringContainsString('All 2 are still held', $this->delivered[0]);
        $rows = $this->db->rows('SELECT m.address, d.frequency, d.period_start, d.state, d.note FROM mail_quarantine_digests d JOIN mailboxes m ON m.id = d.mailbox_id ORDER BY m.address');
        self::assertSame([
            ['address' => 'inbox@empty.example', 'frequency' => 'weekly', 'period_start' => '2026-11-30', 'state' => 'skipped', 'note' => 'Nothing held then is still held: each message was released, deleted or expired.'],
            ['address' => 'inbox@lists.example', 'frequency' => 'weekly', 'period_start' => '2026-11-30', 'state' => 'sent', 'note' => 'Put into the Inbox: 2 of 2 held messages listed.'],
            ['address' => 'inbox@paused.example', 'frequency' => 'weekly', 'period_start' => '2026-11-30', 'state' => 'skipped', 'note' => 'The mailbox is paused.'],
        ], $rows);
    }

    public function testNoRoomRefusalsAndAMailServerThatIsAway(): void
    {
        [$tenant, $mailbox] = $this->setUpTenant('Acme', 'lists.example');
        $this->held($tenant, $mailbox, '2026-12-07T10:00:00Z');

        // away: nothing is decided, the task says so, and the next run goes on
        $this->mail->fail = true;
        $task = new QuarantineDigestTask($this->service(), $this->services->logger());
        self::assertSame('mail_quarantine_digests.send', $task->name());
        self::assertSame(3600, $task->intervalSeconds());
        self::assertSame('sent 0, skipped 0, stopped: the mail server is away', $task->run(self::at('2026-12-08 01:00:00')));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_quarantine_digests'));
        // a 5xx from mk-mail decides nothing either
        $this->mail->fail = false;
        $this->mail->answers = [['status' => 200, 'body' => []], ['status' => 500, 'body' => ['error' => 'store_error']]];
        self::assertSame(['sent' => 0, 'skipped' => 0, 'waiting' => 1], $this->service()->run(self::at('2026-12-08 02:00:00')));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_quarantine_digests'));
        // no room: skipped, with the reason
        $this->mail->answers = [['status' => 200, 'body' => []], ['status' => 409, 'body' => ['error' => 'over_quota']]];
        self::assertSame(['sent' => 0, 'skipped' => 1, 'waiting' => 0], $this->service()->run(self::at('2026-12-08 03:00:00')));
        self::assertSame(['skipped', 'The mailbox had no room for the digest (its quota).'], array_values($this->db->row('SELECT state, note FROM mail_quarantine_digests') ?? []));
        // a header summary mk-mail could not give still lists the message, without a subject
        $digest = $this->mail->calls[count($this->mail->calls) - 1][1]['message'];
        self::assertStringContainsString('Subject: (none)', $digest);
        self::assertStringContainsString('From: (none) (sent by pest@sender.example)', $digest);
    }

    public function testAMessageGoneFromTheStoreAndTheCap(): void
    {
        [$tenant, $mailbox] = $this->setUpTenant('Acme', 'lists.example');
        for ($i = 0; $i < 53; $i++) {
            $this->held($tenant, $mailbox, sprintf('2026-12-07T10:%02d:00Z', $i));
        }
        $this->mail->answers = [['status' => 404, 'body' => ['error' => 'not_held']]];
        self::assertSame(['sent' => 1, 'skipped' => 0, 'waiting' => 0], $this->service()->run(self::at('2026-12-08 01:00:00')));
        self::assertSame(50, count(array_filter($this->mail->calls, static fn (array $c): bool => $c[0] === 'headers')));
        $msg = $this->delivered[0];
        self::assertStringContainsString('52 are still held; these are the first 49:', $msg);
        self::assertStringContainsString('And 3 more.', $msg);
        self::assertLessThanOrEqual(65536, strlen($msg));
        self::assertSame([52, 49], array_map('intval', array_values($this->db->row('SELECT held, listed FROM mail_quarantine_digests') ?? [])));
    }

    public function testWithoutTheMailServerNothingHappens(): void
    {
        [$tenant, $mailbox] = $this->setUpTenant('Acme', 'lists.example');
        $this->held($tenant, $mailbox, '2026-12-07T10:00:00Z');
        $unconfigured = new QuarantineDigestService($this->db, $this->services->tenantRepository(), $this->services->mailTrace(), $this->clock, $this->services->audit(), null, null);
        self::assertSame(['sent' => 0, 'skipped' => 0, 'waiting' => 0], $unconfigured->run(self::at('2026-12-08 01:00:00')));
        self::assertSame([], $this->mail->calls);
    }

    public function testPeriods(): void
    {
        $sunday = self::at('2026-12-06 23:59:59');
        self::assertSame(['2026-11-23', '2026-11-30'], array_map(static fn (\DateTimeImmutable $d): string => $d->format('Y-m-d'), QuarantineDigestService::period('weekly', $sunday, 1)));
        $monday = self::at('2026-12-07 00:00:00');
        self::assertSame(['2026-11-30', '2026-12-07'], array_map(static fn (\DateTimeImmutable $d): string => $d->format('Y-m-d'), QuarantineDigestService::period('weekly', $monday, 1)));
        self::assertSame(['2026-12-05', '2026-12-06'], array_map(static fn (\DateTimeImmutable $d): string => $d->format('Y-m-d'), QuarantineDigestService::period('daily', $monday, 2)));
        $id = QuarantineDigestService::digestId('t', 'm', 'daily', $monday);
        self::assertMatchesRegularExpression('/^[0-9a-f]{32}$/', $id);
        self::assertNotSame($id, QuarantineDigestService::digestId('t', 'm', 'weekly', $monday));
    }
}
