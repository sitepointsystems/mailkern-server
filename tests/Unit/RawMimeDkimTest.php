<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Messages\RawMime;
use PHPUnit\Framework\TestCase;

/**
 * RawMime::oneDkimSignature: no signature by the domain's own Mailkern keys reaches SES (#670), and SES refuses a
 * message with two DKIM-Signature fields, so of the rest the SES path keeps one, the RSA one (#664), and changes
 * nothing else.
 */
final class RawMimeDkimTest extends TestCase
{
    private static function sig(string $alg, string $s, string $eol = "\r\n"): string
    {
        return "DKIM-Signature: v=1;{$eol}\ta={$alg};{$eol}\td=mail.example.com;{$eol}\ts={$s};{$eol}\tbh=AAAA;{$eol}\tb=BBBB{$eol}";
    }

    public function testTheRsaSignatureStaysWhateverTheOrder(): void
    {
        $rest = "From: one@mail.example.com\r\nSubject: hi\r\n\r\nHello.\r\n";
        $ed = self::sig('ed25519-sha256', 'e');
        $rsa = self::sig('rsa-sha256', 'r');
        self::assertSame($rsa . $rest, RawMime::oneDkimSignature($ed . $rsa . $rest));
        self::assertSame($rsa . $rest, RawMime::oneDkimSignature($rsa . $ed . $rest));
        self::assertSame("X-A: 1\r\n" . $rsa . "X-B: 2\r\n" . $rest, RawMime::oneDkimSignature("X-A: 1\r\n" . $ed . $rsa . "X-B: 2\r\n" . $ed . $rest), 'two others go, the rest stays in place');
    }

    public function testWithoutRsaTheFirstStays(): void
    {
        $rest = "From: one@mail.example.com\r\n\r\nHello.\r\n";
        $one = self::sig('ed25519-sha256', 'e1');
        $two = self::sig('ed25519-sha256', 'e2');
        self::assertSame($one . $rest, RawMime::oneDkimSignature($one . $two . $rest));
    }

    public function testOneOrNoneOrNoHeaderIsLeftAlone(): void
    {
        foreach ([
            self::sig('rsa-sha256', 'r') . "From: a@example.com\r\n\r\nx\r\n",
            self::sig('ed25519-sha256', 'e') . "From: a@example.com\r\n\r\nx\r\n",
            "From: a@example.com\r\n\r\nDKIM-Signature: one\r\nDKIM-Signature: two\r\n",
            "no header section at all",
            '',
        ] as $mime) {
            self::assertSame($mime, RawMime::oneDkimSignature($mime));
        }
    }

    /** #670: a signature by the domain's own Mailkern keys never reaches SES; anyone else's stays. */
    public function testMailkernSignaturesGoAndOthersStay(): void
    {
        $rest = "From: one@mail.example.com\r\nSubject: hi\r\n\r\nHello.\r\n";
        $ownEd = self::sig('ed25519-sha256', 'mailkern-202612e');
        $ownRsa = self::sig('rsa-sha256', 'mailkern-202612r');
        $theirs = self::sig('rsa-sha256', 'customer1');
        self::assertSame($rest, RawMime::oneDkimSignature($ownRsa . $rest), 'a lone Mailkern signature goes too');
        self::assertSame($rest, RawMime::oneDkimSignature($ownEd . $ownRsa . $rest));
        self::assertSame($theirs . $rest, RawMime::oneDkimSignature($ownRsa . $theirs . $rest));
        self::assertSame("X-A: 1\r\n" . $theirs . "X-B: 2\r\n" . $rest, RawMime::oneDkimSignature("X-A: 1\r\n" . $ownEd . $theirs . "X-B: 2\r\n" . $ownRsa . $rest));
        $other = self::sig('rsa-sha256', 'notmailkern-1');
        self::assertSame($other . $rest, RawMime::oneDkimSignature($other . $rest), 'only a selector that starts with mailkern- is ours');
        $upper = self::sig('rsa-sha256', 'MAILKERN-202612R', "\n");
        self::assertSame("From: a@example.com\n\nx\n", RawMime::oneDkimSignature($upper . "From: a@example.com\n\nx\n"));
        $body = "From: a@example.com\r\n\r\n" . $ownRsa;
        self::assertSame($body, RawMime::oneDkimSignature($body), 'the body is never touched');
    }

    public function testBareLineFeedsAndCaseWork(): void
    {
        $rest = "From: one@mail.example.com\n\nHello.\n";
        $ed = str_replace('DKIM-Signature', 'dkim-signature', self::sig('ed25519-sha256', 'e', "\n"));
        $rsa = self::sig('RSA-SHA256', 'r', "\n");
        self::assertSame($rsa . $rest, RawMime::oneDkimSignature($ed . $rsa . $rest));
    }
}
