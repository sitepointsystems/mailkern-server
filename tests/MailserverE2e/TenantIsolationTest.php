<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

use Mailkern\Tests\Support\JmapClient;

/** Two tenants on one mail server (docs/MAILSERVER.md, sections 2 and 8, test 14). */
final class TenantIsolationTest extends MailserverLiveCase
{
    /**
     * 14. Two tenants, each with a mailbox on its own domain (mailkern-a.example, mailkern-b.example), each
     * receives a message. Tenant A's credentials fail on B's mailbox over IMAP (POP3 from M3, JMAP from M4).
     * An IMAP UID or JMAP id of A's message used in B's session finds nothing. A's trace search never returns
     * B's events. B's files lie under B's store directory only.
     */
    public function testTwoTenantsNeverSeeEachOthersMailTracesOrCredentials(): void
    {
        $a = $this->tenantWithMailboxes('mailkern-a.example', 'Tenant A', ['one']);
        $b = $this->tenantWithMailboxes('mailkern-b.example', 'Tenant B', ['one']);
        $mbA = $a['mailboxes'][0];
        $mbB = $b['mailboxes'][0];
        self::assertNotSame($a['store'], $b['store']);
        // Markers in the bodies only: the trace keeps Message-IDs, never a body.
        $markerA = 'marker-a-' . bin2hex(random_bytes(8));
        $markerB = 'marker-b-' . bin2hex(random_bytes(8));
        // A gets two messages and B one, so A's second UID is one B's Inbox does not have.
        foreach (['<a1@mailkern-sender.example>', '<a2@mailkern-sender.example>'] as $id) {
            $this->deliver('sender@mailkern-sender.example', $mbA['address'], $a['store'], $mbA['store'], self::message($mbA['address'], $id, $markerA));
        }
        $this->deliver('sender@mailkern-sender.example', $mbB['address'], $b['store'], $mbB['store'], self::message($mbB['address'], '<b1@mailkern-sender.example>', $markerB));

        // A's password on B's address fails over IMAP, POP3 and JMAP; B's own works.
        $imap = $this->imap();
        self::assertSame('NO', $imap->login($mbB['address'], $mbA['password'])['status']);
        $imap->logout();
        $pop = $this->pop3();
        self::assertStringStartsWith('+OK', $pop->command('USER ' . $mbB['address']));
        self::assertStringStartsWith('-ERR', $pop->command('PASS ' . $mbA['password']));
        $pop->quit();
        $jmapA = $this->jmap($mbA['address'], $mbA['password']);
        self::assertSame(401, $jmapA->as($mbB['address'], $mbA['password'])->request('GET', '/.well-known/jmap')['status']);
        $jmapB = $jmapA->as($mbB['address'], $mbB['password']);
        self::assertSame(200, $jmapB->request('GET', '/.well-known/jmap')['status']);

        // A's UIDs in B's session: UID 2 is A's second message and finds nothing in B's Inbox; UID 1 is B's own.
        $imap = $this->imap();
        self::assertSame('OK', $imap->login($mbA['address'], $mbA['password'])['status']);
        self::assertSame('OK', $imap->command('SELECT INBOX')['status']);
        $fetchA = $imap->command('UID FETCH 2 (BODY.PEEK[])');
        self::assertCount(1, $fetchA['literals']);
        self::assertStringContainsString($markerA, $fetchA['literals'][0]);
        $imap->logout();
        $imap = $this->imap();
        self::assertSame('OK', $imap->login($mbB['address'], $mbB['password'])['status']);
        self::assertSame('OK', $imap->command('SELECT INBOX')['status']);
        $fetchB = $imap->command('UID FETCH 2 (BODY.PEEK[])');
        self::assertSame('OK', $fetchB['status']);
        self::assertSame([], $fetchB['literals'], 'A UID of A\'s finds nothing in B\'s Inbox.');
        $all = $imap->command('UID FETCH 1:* (BODY.PEEK[])');
        self::assertCount(1, $all['literals']);
        self::assertStringContainsString($markerB, $all['literals'][0]);
        self::assertStringNotContainsString($markerA, $all['literals'][0]);
        $imap->logout();

        // A's JMAP ids in B's session find nothing, and A cannot name B's account.
        $accountA = JmapClient::accountId($mbA['store']);
        $accountB = JmapClient::accountId($mbB['store']);
        $got = $jmapA->call([
            ['Email/query', ['accountId' => $accountA], 'q'],
            ['Email/get', ['accountId' => $accountA, '#ids' => ['resultOf' => 'q', 'name' => 'Email/query', 'path' => '/ids'], 'properties' => ['blobId', 'threadId']], 'g'],
        ]);
        $emailsA = $got[1][1]['list'];
        self::assertCount(2, $emailsA);
        $idsA = array_column($emailsA, 'id');
        $inB = $jmapB->call([
            ['Email/get', ['accountId' => $accountB, 'ids' => $idsA, 'properties' => ['blobId']], 'g'],
            ['Thread/get', ['accountId' => $accountB, 'ids' => array_column($emailsA, 'threadId')], 't'],
        ]);
        self::assertSame([], $inB[0][1]['list']);
        self::assertEqualsCanonicalizing($idsA, $inB[0][1]['notFound']);
        self::assertSame([], $inB[1][1]['list']);
        foreach ($emailsA as $email) {
            $download = $jmapB->request('GET', "/jmap/download/$accountB/{$email['blobId']}/a.eml?accept=message/rfc822");
            self::assertSame(404, $download['status']);
            self::assertStringNotContainsString($markerA, $download['body']);
        }
        self::assertSame(404, $jmapB->request('GET', "/jmap/download/$accountA/{$emailsA[0]['blobId']}/a.eml")['status']);
        $foreign = $jmapA->call([['Email/get', ['accountId' => $accountB, 'ids' => null], 'g']]);
        self::assertSame('error', $foreign[0][0]);
        self::assertSame('accountNotFound', $foreign[0][1]['type']);

        // The traces: each tenant's search has its own messages only, once mk-mail has shipped them.
        $tenantA = (int) $this->db->value('SELECT id FROM tenants WHERE public_id = ?', [$a['tenant']]);
        $tenantB = (int) $this->db->value('SELECT id FROM tenants WHERE public_id = ?', [$b['tenant']]);
        $trace = $this->services->mailTrace();
        $this->waitFor(fn (): bool => count($trace->search($tenantA, [], 50, null)->items) === 2 && count($trace->search($tenantB, [], 50, null)->items) === 1,
            'the traces of all three messages in the control plane', 90);
        self::assertCount(2, $trace->search($tenantA, ['recipient' => $mbA['address']], 50, null)->items);
        self::assertSame([], $trace->search($tenantA, ['recipient' => $mbB['address']], 50, null)->items);
        self::assertSame([], $trace->search($tenantA, ['message_id' => 'b1@mailkern-sender.example'], 50, null)->items);
        self::assertSame([], $trace->search($tenantB, ['recipient' => $mbA['address']], 50, null)->items);
        $tracesB = array_column($trace->search($tenantB, [], 50, null)->items, 'trace_id');
        self::assertSame([], array_intersect($tracesB, array_column($trace->search($tenantA, [], 50, null)->items, 'trace_id')));

        // The files: B's message lies under B's tenant directory only, and A's under A's.
        $tenants = $this->store . '/tenants';
        foreach ($this->filesUnder($tenants) as $file) {
            $content = (string) file_get_contents($file);
            if (str_contains($content, $markerB)) {
                self::assertStringStartsWith("$tenants/{$b['store']}/", $file);
            }
            if (str_contains($content, $markerA)) {
                self::assertStringStartsWith("$tenants/{$a['store']}/", $file);
            }
        }
        self::assertCount(1, $this->storedMessages($b['store'], $mbB['store']));
        self::assertCount(2, $this->storedMessages($a['store'], $mbA['store']));
    }

    private static function message(string $to, string $messageId, string $marker): string
    {
        return "From: sender@mailkern-sender.example\r\nTo: $to\r\nSubject: For one tenant\r\nMessage-ID: $messageId\r\n\r\nThe body: $marker.\r\n";
    }
}
