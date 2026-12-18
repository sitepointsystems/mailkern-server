<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

use Mailkern\MailServer\CurlHeldMail;
use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\JmapClient;
use Mailkern\Tests\Support\SmtpClient;

/**
 * Test 16 of docs/MAILSERVER.md section 8 against a real mk-mail (M6.3, work item #453): a user's Junk and Not junk
 * train the tenant's learning filter (M6.2), its rule then holds a similar message, and the quarantine's header and
 * release (M6.3) go through mk-mail's internal API on 8025. The messages are our own words, never real mail.
 */
final class JunkTrainingLiveTest extends MailserverLiveCase
{
    private const string SENDER = 'sender@sender.mailkern-e2e.example';

    /** Words only the spam uses, and words only the ham uses. */
    private const array SPAM_WORDS = ['casino', 'jackpot', 'bonus', 'winner', 'lottery', 'prize', 'unclaimed', 'transfer', 'pharmacy', 'discount',
        'crypto', 'guaranteed', 'urgent', 'beneficiary', 'inheritance', 'millions', 'exclusive', 'offer', 'claim', 'free'];
    private const array HAM_WORDS = ['meeting', 'agenda', 'minutes', 'quarterly', 'report', 'invoice', 'project', 'schedule', 'review', 'draft',
        'colleague', 'thanks', 'tomorrow', 'attached', 'budget', 'roadmap', 'standup', 'notes', 'lunch', 'deadline'];

    /** A message of our own: 40 words from one pool, in a random order, with a number that makes each one unique. */
    private static function message(array $words, int $n, string $to): string
    {
        $body = [];
        for ($i = 0; $i < 40; $i++) {
            $body[] = $words[random_int(0, count($words) - 1)];
        }
        return 'From: ' . self::SENDER . "\r\nTo: $to\r\nDate: " . gmdate('D, j M Y H:i:s') . " +0000\r\n"
            . 'Message-ID: <' . bin2hex(random_bytes(8)) . "@sender.mailkern-e2e.example>\r\n"
            . 'Subject: ' . $words[$n % count($words)] . ' ' . $words[($n * 7) % count($words)] . " $n\r\n\r\n"
            . wordwrap(implode(' ', $body), 70, "\r\n") . "\r\n";
    }

    /** IMAP APPEND with a non-synchronising literal (every message here is under its 4 KiB). */
    private static function append(\Mailkern\Tests\Support\ImapClient $imap, string $folder, string $message): void
    {
        $r = $imap->command("APPEND $folder {" . strlen($message) . "+}\r\n$message");
        self::assertSame('OK', $r['status'], $r['text']);
    }

    /**
     * 16. Move messages into Junk and out of it over IMAP and JMAP. The trace shows flagged_spam and flagged_ham.
     * After the training floor, a similar new message is scored by the Bayesian rule. A quarantined message
     * released through the API arrives in INBOX with a released trace event.
     */
    public function testJunkFlagsTrainTheFilterAndAReleaseDelivers(): void
    {
        $t = $this->tenantWithMailboxes('junk.mailkern-e2e.example', 'Junk', ['trainer', 'held']);
        [$trainer, $held] = $t['mailboxes'];
        $actor = Actor::system();
        // the learned rule alone holds a message: bayes_95 and bayes_99 score 2.5 and 3.5
        $this->services->spamPolicyService()->update($actor, $t['tenant'], 0, ['tag' => 1, 'quarantine' => 2, 'reject' => null]);
        $tenantId = (int) $this->db->value('SELECT id FROM tenants WHERE public_id = ?', [$t['tenant']]);
        $flagged = fn (string $event): int => (int) $this->db->value('SELECT COUNT(*) FROM mail_trace_events WHERE tenant_id = ? AND event = ?', [$tenantId, $event]);

        // the floor (200 and 200): spam appended to the Inbox and moved into Junk over IMAP
        $imap = $this->imap();
        self::assertSame('OK', $imap->login($trainer['address'], $trainer['password'])['status']);
        for ($i = 0; $i < 210; $i++) {
            self::append($imap, 'INBOX', self::message(self::SPAM_WORDS, $i, $trainer['address']));
            self::append($imap, 'Junk', self::message(self::HAM_WORDS, $i, $trainer['address']));
        }
        self::assertSame('OK', $imap->command('SELECT INBOX')['status']);
        $moved = $imap->command('MOVE 1:* Junk');
        self::assertSame('OK', $moved['status'], $moved['text']);
        $imap->logout();

        // ham out of Junk into the Inbox over JMAP
        $jmap = $this->jmap($trainer['address'], $trainer['password']);
        $account = JmapClient::accountId($trainer['store']);
        $boxes = $jmap->call([['Mailbox/get', ['accountId' => $account, 'properties' => ['role']], 'm']])[0][1]['list'];
        $role = array_column($boxes, 'id', 'role');
        self::assertArrayHasKey('junk', $role);
        // Junk holds the ham appended there and the spam moved in: the subject's first word tells them apart
        $inJunk = $jmap->call([
            ['Email/query', ['accountId' => $account, 'filter' => ['inMailbox' => $role['junk']], 'limit' => 500], 'q'],
            ['Email/get', ['accountId' => $account, '#ids' => ['resultOf' => 'q', 'name' => 'Email/query', 'path' => '/ids'], 'properties' => ['subject']], 'g'],
        ])[1][1]['list'];
        $hamIds = array_values(array_map(static fn (array $e): string => (string) $e['id'], array_filter($inJunk, static fn (array $e): bool => in_array(explode(' ', (string) $e['subject'])[0], self::HAM_WORDS, true))));
        self::assertCount(210, $hamIds);
        foreach (array_chunk($hamIds, 100) as $chunk) {
            $set = $jmap->call([['Email/set', ['accountId' => $account, 'update' => array_fill_keys($chunk, ['mailboxIds' => [$role['inbox'] => true]])], 's']])[0][1];
            self::assertCount(count($chunk), $set['updated'] ?? [], json_encode($set['notUpdated'] ?? null) ?: '');
        }

        // the trace shows both, from the IMAP and the JMAP sessions
        $this->waitFor(fn (): bool => $flagged('flagged_spam') >= 210 && $flagged('flagged_ham') >= 210, 'the flagged events in the trace', 120);

        // a similar new message is scored by the learned rule, and held; the trainer works through a queue, so try again
        $quarantine = "{$this->store}/tenants/{$t['store']}/quarantine";
        $deadline = time() + 120;
        $n = 1000;
        while ($this->filesUnder($quarantine) === []) {
            self::assertLessThan($deadline, time(), 'no message was held by the learned rule');
            $smtp = new SmtpClient($this->host . ':25');
            $smtp->ehlo('sender.mailkern-e2e.example');
            $smtp->send('MAIL FROM:<' . self::SENDER . '>');
            self::assertSame(250, $smtp->send("RCPT TO:<{$held['address']}>")['code']);
            $data = $smtp->data(self::message(self::SPAM_WORDS, $n++, $held['address']));
            self::assertSame(250, $data['code'], $data['text']);
            $smtp->quit();
            sleep(5);
        }
        $this->waitFor(fn (): bool => (int) $this->db->value("SELECT COUNT(*) FROM mail_quarantine WHERE tenant_id = ? AND state = 'held'", [$tenantId]) >= 1, 'the quarantine list, from the shipped trace', 60);
        $row = $this->db->row("SELECT public_id, trace_id FROM mail_quarantine WHERE tenant_id = ? AND state = 'held' ORDER BY id LIMIT 1", [$tenantId]) ?? self::fail('nothing held');
        $event = (string) $this->db->value("SELECT data FROM mail_trace_events WHERE tenant_id = ? AND trace_id = ? AND event = 'quarantined'", [$tenantId, $row['trace_id']]);
        self::assertMatchesRegularExpression('/"bayes":\s*\{"rule":\s*"bayes_(99|95)"/', $event, 'held by the learned rule');

        // the header, from mk-mail; then the release into the Inbox
        $this->services->useHeldMail(new CurlHeldMail("http://{$this->host}:8025", (string) getenv('MAILSERVER_SERVICE_TOKEN')));
        $quarantine = $this->services->quarantineService();
        $headers = $quarantine->headers($actor, $t['tenant'], (string) $row['public_id']);
        self::assertSame([['name' => null, 'email' => self::SENDER]], $headers['from']);
        self::assertSame([['name' => null, 'email' => $held['address']]], $headers['to']);
        self::assertContains(explode(' ', (string) $headers['subject'])[0], self::SPAM_WORDS);
        self::assertFalse($headers['cut']);
        $before = count($this->storedMessages($t['store'], $held['store']));
        $released = $quarantine->release($actor, $t['tenant'], (string) $row['public_id'], []);
        self::assertSame('released', $released['held_message']['state']);
        self::assertCount($before + 1, $this->storedMessages($t['store'], $held['store']));
        $releasedEvent = json_decode((string) $this->db->value("SELECT data FROM mail_trace_events WHERE tenant_id = ? AND trace_id = ? AND event = 'released'", [$tenantId, $row['trace_id']]), true);
        self::assertIsArray($releasedEvent, 'the released event');
        // the copy is in INBOX under the UID the event names
        $imap = $this->imap();
        self::assertSame('OK', $imap->login($held['address'], $held['password'])['status']);
        self::assertSame('OK', $imap->command('SELECT INBOX')['status']);
        $fetch = $imap->command('UID FETCH ' . (int) $releasedEvent['uid'] . ' (BODY.PEEK[HEADER.FIELDS (FROM)])');
        self::assertSame('OK', $fetch['status'], $fetch['text']);
        self::assertStringContainsString(self::SENDER, implode('', $fetch['literals']));
        $imap->logout();
    }
}
