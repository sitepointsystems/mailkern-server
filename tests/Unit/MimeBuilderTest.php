<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Delivery\Mime\MimeBuilder;
use PHPUnit\Framework\TestCase;

/**
 * The MIME of a message built from fields. Copied from HeySender (tests/Unit/DeliveryMimeBuilderTest, commit
 * 8e7b90f) with Mailkern's changes: several To recipients, the mk- boundary, the caller's own unsubscribe
 * headers, and attachments in the builder (not offered by the API yet).
 */
final class MimeBuilderTest extends TestCase
{
    /** @param array<string, mixed> $overrides */
    private function build(array $overrides = []): string
    {
        $args = array_merge([
            'fromEmail' => 'news@example.com',
            'fromName' => 'Example News',
            'toEmails' => ['reader@example.org'],
            'subject' => 'Hello there',
            'html' => '<p>Hi</p>',
            'text' => "Hi\nsecond line",
            'messageIdLocal' => 'sub_abc123',
            'date' => new \DateTimeImmutable('2026-09-14 20:00:00', new \DateTimeZone('UTC')),
            'replyTo' => null,
            'unsubscribeUrl' => null,
            'unsubscribeMailto' => null,
            'oneClick' => false,
            'feedbackId' => null,
            'extraHeaders' => [],
        ], $overrides);
        return (new MimeBuilder())->build(...$args);
    }

    /** @return array<string, string> */
    private static function headers(string $raw): array
    {
        [$head] = explode("\r\n\r\n", $raw, 2);
        $unfolded = preg_replace("/\r\n[ \t]+/", ' ', $head) ?? $head;
        $out = [];
        foreach (explode("\r\n", $unfolded) as $line) {
            [$name, $value] = explode(':', $line, 2);
            $out[$name] = ltrim($value);
        }
        return $out;
    }

    public function testCoreHeadersUseCrlfAndMessageIdOnSenderDomain(): void
    {
        $raw = $this->build(['replyTo' => 'reply@example.com']);
        self::assertStringNotContainsString("\r\n\r\n\r\n", $raw);
        self::assertSame(0, preg_match("/(?<!\r)\n/", $raw), 'every line break must be CRLF');
        $h = self::headers($raw);
        self::assertSame('Example News <news@example.com>', $h['From']);
        self::assertSame('reader@example.org', $h['To']);
        self::assertSame('reply@example.com', $h['Reply-To']);
        self::assertSame('<sub_abc123@example.com>', $h['Message-ID']);
        self::assertSame('1.0', $h['MIME-Version']);
        self::assertSame('Mon, 14 Sep 2026 20:00:00 +0000', $h['Date']);
        self::assertStringStartsWith('multipart/alternative; boundary="mk-', $h['Content-Type']);
        self::assertArrayNotHasKey('List-Unsubscribe', $h);
    }

    public function testSeveralRecipientsShareOneFoldedToHeader(): void
    {
        $raw = $this->build(['toEmails' => ['a@example.org', 'b@example.org', 'c@example.org']]);
        self::assertStringContainsString("To: a@example.org,\r\n b@example.org,\r\n c@example.org\r\n", $raw);
        self::assertSame('a@example.org, b@example.org, c@example.org', self::headers($raw)['To']);
    }

    public function testNonAsciiSubjectAndNameAreRfc2047EncodedAndDecodeBack(): void
    {
        $subject = 'Rødgrød med fløde og en meget lang emnelinje der skal deles op i flere kodede ord 🎉';
        $raw = $this->build(['subject' => $subject, 'fromName' => 'Søren Ærø']);
        $h = self::headers($raw);
        self::assertStringStartsWith('=?UTF-8?B?', $h['Subject']);
        preg_match_all('/=\?UTF-8\?B\?([A-Za-z0-9+\/=]+)\?=/', $h['Subject'], $words);
        self::assertGreaterThan(1, count($words[1]), 'long subjects are split into several encoded words');
        self::assertSame($subject, implode('', array_map('base64_decode', $words[1])));
        foreach ($words[0] as $word) {
            self::assertLessThanOrEqual(75, strlen($word));
        }
        [$head] = explode("\r\n\r\n", $raw, 2);
        foreach (explode("\r\n", $head) as $line) {
            self::assertLessThanOrEqual(998, strlen($line));
        }
        self::assertStringContainsString('<news@example.com>', $h['From']);
        self::assertStringStartsWith('=?UTF-8?B?', $h['From']);
    }

    public function testQuotedNameWithPunctuation(): void
    {
        $h = self::headers($this->build(['fromName' => 'Example Inc. "Deals"']));
        self::assertSame('"Example Inc. \"Deals\"" <news@example.com>', $h['From']);
    }

    public function testListUnsubscribeWithOneClickAndMailto(): void
    {
        $h = self::headers($this->build(['unsubscribeUrl' => 'https://app.example.com/u/tok.en', 'unsubscribeMailto' => 'unsub@example.com', 'oneClick' => true, 'feedbackId' => 'campaign:tnt_1:mailkern']));
        self::assertSame('<https://app.example.com/u/tok.en>, <mailto:unsub@example.com?subject=unsubscribe>', $h['List-Unsubscribe']);
        self::assertSame('List-Unsubscribe=One-Click', $h['List-Unsubscribe-Post']);
        self::assertSame('campaign:tnt_1:mailkern', $h['Feedback-ID']);
    }

    public function testOneClickHeaderNeedsAnHttpsUnsubscribeUrl(): void
    {
        $h = self::headers($this->build(['unsubscribeMailto' => 'unsub@example.com', 'oneClick' => true]));
        self::assertArrayHasKey('List-Unsubscribe', $h);
        self::assertArrayNotHasKey('List-Unsubscribe-Post', $h);
    }

    public function testTheCallersOwnUnsubscribeHeadersAreWrittenAsGiven(): void
    {
        $link = '<https://example.com/unsubscribe?u=a-very-long-token-' . str_repeat('x', 80) . '>, <mailto:unsub@example.com>';
        $raw = $this->build(['extraHeaders' => ['List-Unsubscribe' => $link, 'List-Unsubscribe-Post' => 'List-Unsubscribe=One-Click']]);
        self::assertStringContainsString("List-Unsubscribe: $link\r\n", $raw, 'never encoded or folded: a mailbox must be able to follow it');
        self::assertStringContainsString("List-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n", $raw);
    }

    public function testHeaderInjectionIsNeutralised(): void
    {
        $raw = $this->build(['subject' => "Hi\r\nBcc: victim@example.net", 'extraHeaders' => ['X-Entity-Ref-ID' => "ref\r\nX-Evil: 1", 'Bcc' => 'someone@example.net']]);
        $h = self::headers($raw);
        self::assertArrayNotHasKey('Bcc', $h);
        self::assertArrayNotHasKey('X-Evil', $h);
        self::assertSame('HiBcc: victim@example.net', $h['Subject']);
        self::assertSame('refX-Evil: 1', $h['X-Entity-Ref-ID']);
    }

    public function testBodyPartsAreQuotedPrintableAndDecodeToTheInput(): void
    {
        $html = '<p style="color:red">Ærlig talt = 100% ' . str_repeat('lang linje ', 20) . '</p>';
        $raw = $this->build(['html' => $html, 'text' => "Linje 1\nLinje 2 = ok"]);
        [, $body] = explode("\r\n\r\n", $raw, 2);
        preg_match('/boundary="([^"]+)"/', $raw, $m);
        $parts = explode('--' . $m[1], $body);
        self::assertCount(4, $parts, 'preamble, text, html, closing');
        [$textHead, $textBody] = explode("\r\n\r\n", ltrim($parts[1], "\r\n"), 2);
        [$htmlHead, $htmlBody] = explode("\r\n\r\n", ltrim($parts[2], "\r\n"), 2);
        self::assertStringContainsString('text/plain; charset=utf-8', $textHead);
        self::assertStringContainsString('text/html; charset=utf-8', $htmlHead);
        self::assertSame("Linje 1\r\nLinje 2 = ok", quoted_printable_decode(rtrim($textBody, "\r\n")));
        self::assertSame($html, quoted_printable_decode(rtrim($htmlBody, "\r\n")));
        foreach (explode("\r\n", $htmlBody) as $line) {
            self::assertLessThanOrEqual(76, strlen($line));
        }
        self::assertStringEndsWith('--' . $m[1] . "--\r\n", $raw);
    }
}
