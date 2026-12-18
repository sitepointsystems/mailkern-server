<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Messages\RawMime;
use PHPUnit\Framework\TestCase;

/** A caller's raw message, read just enough to send it safely and never rewritten beyond that. */
final class RawMimeTest extends TestCase
{
    private const string MESSAGE = "From: \"Doe, Jane\" <Jane@Example.com>\nTo: reader@example.org\nBcc: hidden@example.net,\n other@example.net\nSubject: =?UTF-8?B?UsO4ZGdyw7hk?=\nMessage-ID: <abc@example.com>\nDate: Mon, 14 Sep 2026 20:00:00 +0000\nContent-Type: text/plain; charset=utf-8\n\nHello\nBcc: this line is body, not a header\n";

    public function testLineEndingsBecomeCrlfAndBccHeadersAreRemovedWithTheirContinuations(): void
    {
        $read = RawMime::read(self::MESSAGE);
        self::assertNull($read['error']);
        self::assertSame(0, preg_match("/(?<!\r)\n/", $read['mime']), 'every line break is CRLF');
        [$head, $body] = explode("\r\n\r\n", $read['mime'], 2);
        self::assertStringNotContainsStringIgnoringCase('bcc', $head);
        self::assertStringNotContainsString('hidden@example.net', $head);
        self::assertStringNotContainsString('other@example.net', $head);
        self::assertSame("Hello\r\nBcc: this line is body, not a header\r\n", $body, 'the body is left as it is');
        self::assertStringStartsWith('From: "Doe, Jane" <Jane@Example.com>', $head, 'kept headers are not rewritten');
    }

    public function testFromSubjectMessageIdAndDateAreRead(): void
    {
        $read = RawMime::read(self::MESSAGE);
        self::assertSame('jane@example.com', $read['from']);
        self::assertSame('Rødgrød', $read['subject']);
        self::assertSame('<abc@example.com>', $read['message_id']);
        self::assertTrue($read['has_date']);

        $bare = RawMime::read("From: a@example.com\r\n\r\nBody");
        self::assertSame(['a@example.com', '', null, false], [$bare['from'], $bare['subject'], $bare['message_id'], $bare['has_date']]);
    }

    public function testAMissingHeaderIsAddedInFront(): void
    {
        $mime = RawMime::read("From: a@example.com\r\n\r\nBody")['mime'];
        $with = RawMime::withHeader($mime, 'Message-ID', "<sub_1@example.com>\r\nX-Evil: 1");
        self::assertStringStartsWith("Message-ID: <sub_1@example.com>X-Evil: 1\r\nFrom: a@example.com\r\n\r\nBody", $with, 'one clean line: no header can be smuggled in');
    }

    public function testWhatIsNotAMessageIsRefusedWithAReason(): void
    {
        foreach ([
            'not UTF-8' => ["From: a@example.com\r\n\r\n\xC3\x28", 'encoding'],
            'no empty line' => ['From: a@example.com', 'format'],
            'body only' => ["\r\n\r\nHello", 'format'],
            'a continuation first' => [" folded\r\nFrom: a@example.com\r\n\r\nx", 'format'],
            'a line that is no header' => ["From: a@example.com\r\nnot a header\r\n\r\nx", 'format'],
            'no From' => ["To: b@example.com\r\n\r\nx", 'from_missing'],
            'two From headers' => ["From: a@example.com\r\nFrom: c@example.com\r\n\r\nx", 'from_missing'],
            'two addresses in From' => ["From: a@example.com, c@example.com\r\n\r\nx", 'from_invalid'],
            'two bracketed addresses' => ["From: A <a@example.com>, C <c@example.com>\r\n\r\nx", 'from_invalid'],
            'no address in From' => ["From: nobody\r\n\r\nx", 'from_invalid'],
        ] as $case => [$raw, $code]) {
            $read = RawMime::read($raw);
            self::assertSame($code, $read['error']['code'] ?? null, $case);
            self::assertNotSame('', $read['error']['message'] ?? '', $case);
        }
    }
}
