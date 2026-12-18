<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\MailServer\QuarantineDigest;
use PHPUnit\Framework\TestCase;

/**
 * The quarantine digest's message (M6.4): always of the form mk-mail's quarantine.CheckDigest takes, and what a
 * spammer wrote made harmless.
 */
final class QuarantineDigestTest extends TestCase
{
    /** @param list<array<string, mixed>> $items */
    private static function digest(array $items, int $held = 0, ?string $link = 'https://mailkern.example/tenants/ten_X/quarantine?mailbox=mbx_Y', string $frequency = 'daily'): string
    {
        $utc = new \DateTimeZone('UTC');
        return QuarantineDigest::message([
            'address' => 'inbox@lists.example', 'digest_id' => str_repeat('ab', 16), 'frequency' => $frequency,
            'period_start' => new \DateTimeImmutable('2026-12-07', $utc), 'period_end' => new \DateTimeImmutable($frequency === 'weekly' ? '2026-12-14' : '2026-12-08', $utc),
            'now' => new \DateTimeImmutable('2026-12-08 01:00:00', $utc), 'held' => $held ?: count($items), 'link' => $link,
            'items' => $items,
        ]);
    }

    /** @return array<string, mixed> */
    private static function item(?string $subject, ?string $from = 'a@sender.example', ?string $sender = 'b@sender.example'): array
    {
        $utc = new \DateTimeZone('UTC');
        return ['held_at' => new \DateTimeImmutable('2026-12-07 10:00', $utc), 'expires_at' => new \DateTimeImmutable('2027-01-06 10:00', $utc), 'sender' => $sender, 'from' => $from, 'subject' => $subject];
    }

    /** The rules of mk-mail's quarantine.CheckDigest, which refuses any other message. */
    private static function assertTakenByMkMail(string $msg): void
    {
        self::assertLessThanOrEqual(65536, strlen($msg));
        self::assertTrue(mb_check_encoding($msg, 'UTF-8'));
        self::assertStringNotContainsString("\0", $msg);
        self::assertStringEndsWith("\r\n", $msg);
        $lines = explode("\r\n", substr($msg, 0, -2));
        $seen = [];
        $inHeader = true;
        foreach ($lines as $line) {
            self::assertDoesNotMatchRegularExpression('/[\r\n]/', $line, 'a bare CR or LF');
            self::assertLessThanOrEqual(998, strlen($line));
            if (!$inHeader) {
                continue;
            }
            if ($line === '') {
                $inHeader = false;
                continue;
            }
            self::assertMatchesRegularExpression('/^[\x20-\x7e\t]+$/', $line, 'an ASCII header');
            self::assertMatchesRegularExpression('/^[^\s:]+:/', $line, 'a field');
            $name = strtolower(strstr($line, ':', true) ?: '');
            $seen[$name] = ($seen[$name] ?? 0) + 1;
        }
        self::assertFalse($inHeader, 'a body');
        foreach (['from', 'to', 'subject', 'date', 'message-id', 'auto-submitted'] as $f) {
            self::assertSame(1, $seen[$f] ?? 0, $f);
        }
        self::assertStringContainsString("\r\nAuto-Submitted: auto-generated\r\n", $msg);
    }

    /** D25 (docs/VIRUS-SCANNING.md, slice V5): a virus hold is listed as held for a virus, without the virus's name. */
    public function testAVirusHoldIsListedWithoutItsName(): void
    {
        $both = self::digest([self::item('Invoice'), ['virus' => true] + self::item('Your parcel')]);
        self::assertTakenByMkMail($both);
        self::assertStringContainsString('because it looked like spam or contained a virus', str_replace("\r\n", ' ', $both));
        self::assertSame(1, substr_count($both, "   Held: virus\r\n"));
        self::assertMatchesRegularExpression('/Subject: Your parcel\r\n   Held: virus\r\n/', $both);
        self::assertStringNotContainsString('EICAR', $both);
        $virus = self::digest([['virus' => true] + self::item('Your parcel')]);
        self::assertStringContainsString('because it contained a virus', str_replace("\r\n", ' ', $virus));
        $spam = self::digest([self::item('Hello')]);
        self::assertStringContainsString('because it looked like spam.', str_replace("\r\n", ' ', $spam));
        self::assertStringNotContainsString('Held: virus', $spam);
    }

    public function testTheForm(): void
    {
        $msg = self::digest([self::item('Hello there'), self::item(null, null, null)]);
        self::assertTakenByMkMail($msg);
        self::assertStringStartsWith("From: Quarantine digest <no-reply@lists.example>\r\nTo: <inbox@lists.example>\r\nSubject: 2 messages held in quarantine for inbox@lists.example on 2026-12-07 (UTC)\r\nDate: Tue, 08 Dec 2026 01:00:00 +0000\r\nMessage-ID: <qd.abababababababababababababababab@lists.example>\r\n", $msg);
        self::assertStringContainsString("1. Held 2026-12-07 10:00 UTC, deleted on 2027-01-06 unless released\r\n   From: a@sender.example (sent by b@sender.example)\r\n   Subject: Hello there\r\n", $msg);
        self::assertStringContainsString("2. Held 2026-12-07 10:00 UTC, deleted on 2027-01-06 unless released\r\n   From: (none)\r\n   Subject: (none)\r\n", $msg);
        self::assertStringContainsString("\r\nhttps://mailkern.example/tenants/ten_X/quarantine?mailbox=mbx_Y\r\n", $msg);
        // without a known address there is no link at all
        $noLink = self::digest([self::item('x')], link: null);
        self::assertTakenByMkMail($noLink);
        self::assertStringNotContainsString('https://', $noLink);
        // a weekly one names its week, Monday to Sunday
        self::assertStringContainsString('in the week of 2026-12-07 to 2026-12-13 (UTC)', self::digest([self::item('x')], frequency: 'weekly'));
        // the same sender twice is shown once
        self::assertStringContainsString("   From: a@sender.example\r\n", self::digest([self::item('x', 'a@sender.example', 'a@sender.example')]));
    }

    public function testWhatASpammerWroteIsMadeHarmless(): void
    {
        self::assertSame('Claim at https[:]//evil[.]example/x and www[.]evil[.]example', QuarantineDigest::subject("Claim at https://evil.example/x and www.evil.example"));
        self::assertSame('Pay at bank[.]example[.]com today', QuarantineDigest::subject('Pay at bank.example.com today'));
        self::assertSame('javascript[:]//x', QuarantineDigest::subject('javascript://x'));
        // bidirectional overrides and zero-width characters go; control characters and line breaks become spaces
        self::assertSame('Invoicefdp[.]exe', QuarantineDigest::subject("Invoice\u{202E}fdp\u{200B}.exe"), 'invisible characters go; a file name looks like a domain to the rule and stays harmless');
        self::assertSame('a b [31m c', QuarantineDigest::subject("a\r\nb\x1b[31m c"));
        self::assertNull(QuarantineDigest::subject("\u{200B} \t"));
        self::assertNull(QuarantineDigest::subject("bad \xff UTF-8"));
        $long = QuarantineDigest::subject(str_repeat('é', 500));
        self::assertSame(QuarantineDigest::MAX_SUBJECT, mb_strlen((string) $long));
        self::assertStringEndsWith('…', (string) $long);
        // an address that is not plain ASCII is not shown
        self::assertNull(QuarantineDigest::address('ü@sender.example'));
        self::assertSame('a@sender.example', QuarantineDigest::address(' a@sender.example '));

        $msg = self::digest([self::item("Line one\r\nBcc: victim@example.com\r\n\r\nInjected"), self::item(str_repeat('x', 2000)), self::item(str_repeat('word ', 300))]);
        self::assertTakenByMkMail($msg);
        self::assertStringNotContainsString("\r\nBcc:", $msg, 'no header injection');
    }

    public function testFiftyAtMostAndTheSizeLimit(): void
    {
        $items = array_fill(0, 60, self::item(str_repeat('ä', 400), str_repeat('a', 230) . '@sender.example', str_repeat('b', 230) . '@sender.example'));
        $msg = self::digest($items, 75);
        self::assertTakenByMkMail($msg);
        self::assertStringContainsString('75 are still held; these are the first 50:', $msg);
        self::assertStringContainsString('And 25 more.', $msg);
        self::assertStringContainsString("\r\n50. Held", $msg);
        self::assertStringNotContainsString("\r\n51. Held", $msg);
    }

    public function testAnAddressThatIsNotAsciiIsRefused(): void
    {
        $this->expectException(\InvalidArgumentException::class);
        QuarantineDigest::message([
            'address' => 'ü@lists.example', 'digest_id' => str_repeat('ab', 16), 'frequency' => 'daily',
            'period_start' => new \DateTimeImmutable('2026-12-07'), 'period_end' => new \DateTimeImmutable('2026-12-08'),
            'now' => new \DateTimeImmutable('2026-12-08'), 'held' => 1, 'link' => null, 'items' => [self::item('x')],
        ]);
    }
}
