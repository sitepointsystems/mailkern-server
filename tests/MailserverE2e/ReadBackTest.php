<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

use Mailkern\Tests\Support\JmapClient;

/** The same message over every read protocol (docs/MAILSERVER.md, section 8, tests 13 and 15). */
final class ReadBackTest extends MailserverLiveCase
{
    /**
     * 13. Deliver a message with 8-bit text, a long folded header and an attachment. UID FETCH BODY.PEEK[] returns
     * exactly the bytes stored (our headers followed by the original), and RFC822.SIZE matches their length.
     */
    public function testImapReturnsTheStoredBytesExactly(): void
    {
        $setup = $this->tenantWithMailboxes('mailkern-read.example', 'Read-back tenant', ['one']);
        $mb = $setup['mailboxes'][0];
        $message = self::message('<stored-bytes@mailkern-sender.example>', $mb['address']);
        $this->deliver('sender@mailkern-sender.example', $mb['address'], $setup['store'], $mb['store'], $message);

        $files = $this->storedMessages($setup['store'], $mb['store']);
        self::assertCount(1, $files);
        $stored = (string) file_get_contents($files[0]);
        self::assertStringEndsWith($message, $stored, 'The store keeps the original after our header fields.');
        self::assertStringStartsWith('Return-Path: <sender@mailkern-sender.example>', $stored);
        self::assertStringContainsString("\r\nReceived: from sender.mailkern-e2e.example", $stored);

        $imap = $this->imap();
        self::assertSame('OK', $imap->login($mb['address'], $mb['password'])['status']);
        $fetched = $this->imapOnlyMessage($imap);
        self::assertSame($stored, $fetched['bytes']);
        self::assertSame(strlen($stored), $fetched['size']);
        $imap->logout();
    }

    /**
     * 15. Read one delivered message over IMAP (BODY.PEEK[]), POP3 (RETR, after dot-unstuffing) and JMAP (Email/get
     * for its blobId, then the download URL). The three byte strings are equal, and so are the parsed headers.
     * POP3 joins at M3; the test is green when JMAP joins at M4.
     */
    public function testImapPop3AndJmapReturnTheSameBytesAndHeaders(): void
    {
        $setup = $this->tenantWithMailboxes('mailkern-three.example', 'Read-back tenant', ['one']);
        $mb = $setup['mailboxes'][0];
        $message = self::message('<three-ways@mailkern-sender.example>', $mb['address']);
        $this->deliver('sender@mailkern-sender.example', $mb['address'], $setup['store'], $mb['store'], $message);

        $imap = $this->imap();
        self::assertSame('OK', $imap->login($mb['address'], $mb['password'])['status']);
        $viaImap = $this->imapOnlyMessage($imap)['bytes'];
        $imap->logout();
        self::assertStringEndsWith($message, $viaImap);

        $pop = $this->pop3();
        self::assertStringStartsWith('+OK', $pop->command('USER ' . $mb['address']));
        self::assertStringStartsWith('+OK', $pop->command('PASS ' . $mb['password']));
        $retr = $pop->multiline('RETR 1');
        self::assertSame('+OK ' . strlen($viaImap) . ' octets', $retr['status']);
        $viaPop3 = $retr['body'];
        $pop->quit();

        $jmap = $this->jmap($mb['address'], $mb['password']);
        $account = JmapClient::accountId($mb['store']);
        self::assertArrayHasKey($account, $jmap->session()['accounts'] ?? []);
        $responses = $jmap->call([
            ['Email/query', ['accountId' => $account], 'q'],
            ['Email/get', ['accountId' => $account, '#ids' => ['resultOf' => 'q', 'name' => 'Email/query', 'path' => '/ids'], 'properties' => ['blobId', 'size', 'messageId']], 'g'],
        ]);
        $list = $responses[1][1]['list'] ?? [];
        self::assertCount(1, $list, json_encode($responses, JSON_THROW_ON_ERROR));
        self::assertSame(['three-ways@mailkern-sender.example'], $list[0]['messageId']);
        self::assertSame(strlen($viaImap), $list[0]['size']);
        $download = $jmap->request('GET', "/jmap/download/$account/{$list[0]['blobId']}/message.eml?accept=message/rfc822");
        self::assertSame(200, $download['status'], $download['body']);
        self::assertSame('message/rfc822', $download['headers']['content-type'] ?? null);
        $viaJmap = $download['body'];

        self::assertSame($viaImap, $viaPop3, 'POP3 returns the bytes IMAP returns.');
        self::assertSame($viaImap, $viaJmap, 'JMAP returns the bytes IMAP returns.');
        $headers = self::headers($viaImap);
        self::assertSame($headers, self::headers($viaPop3));
        self::assertSame($headers, self::headers($viaJmap));
        self::assertContains(['subject', '=?UTF-8?Q?Gr=C3=BC=C3=9Fe?= with a long subject that a client folds over two lines'], $headers);
    }

    /** 8-bit text, a folded encoded Subject, lines that start with dots and a base64 attachment. */
    private static function message(string $messageId, string $to): string
    {
        return "From: Sender <sender@mailkern-sender.example>\r\nTo: $to\r\n"
            . "Subject: =?UTF-8?Q?Gr=C3=BC=C3=9Fe?= with a long subject that a client\r\n folds over two lines\r\n"
            . "Message-ID: $messageId\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"b1\"\r\n\r\n"
            . "--b1\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n"
            . "Gr\xc3\xbc\xc3\x9fe aus K\xc3\xb6ln.\r\n.\r\n..two dots\r\n"
            . "--b1\r\nContent-Type: application/octet-stream; name=\"a.bin\"\r\nContent-Transfer-Encoding: base64\r\n\r\nAAECAwQFBgc=\r\n--b1--\r\n";
    }
}
