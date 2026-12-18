<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Kernel\Failure;
use Mailkern\Messages\MessageRules;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

/** What a submission and an update may hold: what is accepted, how it is cleaned, and what is refused with which code. */
final class MessageRulesTest extends TestCase
{
    private \DateTimeImmutable $now;

    protected function setUp(): void
    {
        $this->now = new \DateTimeImmutable('2026-12-03 12:00:00', new \DateTimeZone('UTC'));
    }

    /** @return array<string, mixed> */
    private static function valid(array $overrides = []): array
    {
        return $overrides + ['from' => 'news@example.com', 'to' => ['reader@example.org'], 'subject' => 'Hello', 'text' => 'Hi'];
    }

    public function testASendIsCleanedRecipientsCanonicalAndDeduplicated(): void
    {
        $clean = MessageRules::forSend(self::valid([
            'from' => ' News@Example.COM ',
            'from_name' => 'Example News',
            'to' => ['Reader@Example.org', 'reader@example.org', 'second@example.org'],
            'html' => '<p>Hi</p>',
            'reply_to' => 'Reply@Example.com',
            'headers' => ['X-Entity-Ref-ID' => 'order-1', 'List-Unsubscribe' => '<https://example.com/u/1>, <mailto:u@example.com>', 'List-Unsubscribe-Post' => 'List-Unsubscribe=One-Click'],
            'tags' => ['zeta' => 'z', 'campaign' => 'welcome-1'],
            'scheduled_at' => '2026-12-10T08:00:00Z',
        ]), $this->now);
        self::assertSame('news@example.com', $clean['from']);
        self::assertSame(['reader@example.org', 'second@example.org'], $clean['to']);
        self::assertSame('reply@example.com', $clean['reply_to']);
        self::assertSame(['campaign' => 'welcome-1', 'zeta' => 'z'], $clean['tags'], 'tags are sorted, so the same tags hash the same');
        self::assertSame('2026-12-10 08:00:00.000', $clean['scheduled_at']);
        self::assertSame(3, count($clean['headers']));

        $minimal = MessageRules::forSend(self::valid(['to' => 'one@example.org']), $this->now);
        self::assertSame(['one@example.org'], $minimal['to'], 'one address may be given as text');
        self::assertSame(['', '', null, [], [], null], [$minimal['from_name'], $minimal['html'], $minimal['reply_to'], $minimal['headers'], $minimal['tags'], $minimal['scheduled_at']]);
    }

    /** @return iterable<string, array{array<string, mixed>, string, string}> */
    public static function refusedSends(): iterable
    {
        yield 'no from' => [['from' => null], '/from', 'required'];
        yield 'from not an address' => [['from' => 'news'], '/from', 'format'];
        yield 'no to' => [['to' => null], '/to', 'required'];
        yield 'empty to' => [['to' => []], '/to', 'type'];
        yield 'to is an object' => [['to' => ['a' => 'x@example.org']], '/to', 'type'];
        yield 'fifty-one recipients' => [['to' => array_map(static fn (int $i): string => "r$i@example.org", range(1, 51))], '/to', 'max_items'];
        yield 'a bad recipient' => [['to' => ['ok@example.org', 'not-an-address']], '/to/1', 'format'];
        yield 'no subject' => [['subject' => null], '/subject', 'required'];
        yield 'subject too long' => [['subject' => str_repeat('s', 999)], '/subject', 'max_length'];
        yield 'neither text nor html' => [['text' => null], '/text', 'required'];
        yield 'blank text' => [['text' => '   '], '/text', 'required'];
        yield 'html not UTF-8' => [['html' => "\xC3\x28"], '/html', 'type'];
        yield 'reply-to not an address' => [['reply_to' => 'nobody'], '/reply_to', 'format'];
        yield 'a header Mailkern sets' => [['headers' => ['Message-ID' => '<x@example.com>']], '/headers/Message-ID', 'not_allowed'];
        yield 'a header with a line break' => [['headers' => ['X-Priority' => "1\r\nBcc: x@example.net"]], '/headers/X-Priority', 'format'];
        yield 'an http unsubscribe link' => [['headers' => ['List-Unsubscribe' => '<http://example.com/u>']], '/headers/List-Unsubscribe', 'format'];
        yield 'another unsubscribe-post' => [['headers' => ['List-Unsubscribe-Post' => 'yes']], '/headers/List-Unsubscribe-Post', 'format'];
        yield 'headers as a list' => [['headers' => ['X-Priority: 1']], '/headers', 'type'];
        yield 'eleven tags' => [['tags' => array_combine(array_map(static fn (int $i): string => "t$i", range(1, 11)), array_fill(0, 11, 'v'))], '/tags', 'max_items'];
        yield 'a tag of Mailkern' => [['tags' => ['mk_msg' => 'x']], '/tags/mk_msg', 'format'];
        yield 'a tag name with a space' => [['tags' => ['my tag' => 'x']], '/tags/my tag', 'format'];
        yield 'a tag value SES refuses' => [['tags' => ['campaign' => 'a/b']], '/tags/campaign', 'format'];
        yield 'an empty tag value' => [['tags' => ['campaign' => '']], '/tags/campaign', 'format'];
        yield 'scheduled in the past' => [['scheduled_at' => '2026-12-01T00:00:00Z'], '/scheduled_at', 'past'];
        yield 'scheduled too far ahead' => [['scheduled_at' => '2027-01-03T12:00:01Z'], '/scheduled_at', 'too_late'];
        yield 'scheduled not a time' => [['scheduled_at' => 'tomorrow'], '/scheduled_at', 'format'];
        yield 'cc is not offered' => [['cc' => ['x@example.org']], '/cc', 'unknown_field'];
    }

    /** @param array<string, mixed> $overrides */
    #[DataProvider('refusedSends')]
    public function testASendRefuses(array $overrides, string $pointer, string $code): void
    {
        $input = array_filter(self::valid($overrides) + $overrides, static fn (mixed $v): bool => $v !== null);
        self::assertSame([$pointer, $code], $this->firstError(fn () => MessageRules::forSend($input, $this->now)));
    }

    public function testASendOverTenMegabytesIsRefused(): void
    {
        self::assertSame(['/html', 'too_large'], $this->firstError(fn () => MessageRules::forSend(self::valid(['text' => str_repeat('a', 6 * 1024 * 1024), 'html' => str_repeat('b', 5 * 1024 * 1024)]), $this->now)));
    }

    public function testARawSendReadsTheMessageAndChecksItsFromDomain(): void
    {
        $clean = MessageRules::forSendMime(['from' => 'bounce@example.com', 'to' => ['reader@example.org'], 'raw' => "From: News <news@example.com>\nSubject: Hi\n\nBody", 'tags' => ['a' => 'b']], $this->now);
        self::assertSame(['bounce@example.com', ['reader@example.org'], 'news@example.com', 'Hi', null, false, ['a' => 'b']], [$clean['from'], $clean['to'], $clean['from_header'], $clean['subject'], $clean['message_id'], $clean['has_date'], $clean['tags']]);
        self::assertSame("From: News <news@example.com>\r\nSubject: Hi\r\n\r\nBody", $clean['raw']);

        $mismatch = ['from' => 'news@example.com', 'to' => ['r@example.org'], 'raw' => "From: someone@other.example\r\n\r\nx"];
        self::assertSame(['/raw', 'from_mismatch'], $this->firstError(fn () => MessageRules::forSendMime($mismatch, $this->now)));
        self::assertSame(['/raw', 'required'], $this->firstError(fn () => MessageRules::forSendMime(['from' => 'a@example.com', 'to' => ['r@example.org']], $this->now)));
        self::assertSame(['/raw', 'type'], $this->firstError(fn () => MessageRules::forSendMime(['from' => 'a@example.com', 'to' => ['r@example.org'], 'raw' => ['x']], $this->now)));
        self::assertSame(['/raw', 'from_missing'], $this->firstError(fn () => MessageRules::forSendMime(['from' => 'a@example.com', 'to' => ['r@example.org'], 'raw' => "To: r@example.org\r\n\r\nx"], $this->now)));
        self::assertSame(['/raw', 'too_large'], $this->firstError(fn () => MessageRules::forSendMime(['from' => 'a@example.com', 'to' => ['r@example.org'], 'raw' => "From: a@example.com\r\n\r\n" . str_repeat('x', MessageRules::MAX_BYTES)], $this->now)));
        self::assertSame(['/html', 'unknown_field'], $this->firstError(fn () => MessageRules::forSendMime(['from' => 'a@example.com', 'to' => ['r@example.org'], 'raw' => "From: a@example.com\r\n\r\nx", 'html' => '<p>'], $this->now)));
    }

    public function testAnUpdateTakesOnlyTagsAndTheSchedule(): void
    {
        self::assertSame(['tags' => ['a' => 'b'], 'scheduled_at' => null], MessageRules::forUpdate(['tags' => ['a' => 'b'], 'scheduled_at' => null], $this->now));
        self::assertSame([], MessageRules::forUpdate([], $this->now));
        foreach (['from', 'to', 'subject', 'text', 'html', 'raw'] as $fixed) {
            self::assertSame(["/$fixed", 'read_only'], $this->firstError(fn () => MessageRules::forUpdate([$fixed => 'x'], $this->now)), $fixed);
        }
        self::assertSame(['/scheduled_at', 'past'], $this->firstError(fn () => MessageRules::forUpdate(['scheduled_at' => '2026-12-03T11:59:59Z'], $this->now)));
    }

    public function testTheIdempotencyKeyIsPrintableAsciiOfAtMost255(): void
    {
        self::assertNull(MessageRules::idempotencyKey(null));
        self::assertNull(MessageRules::idempotencyKey(''));
        self::assertSame('order-1/retry:2', MessageRules::idempotencyKey('order-1/retry:2'));
        self::assertSame(str_repeat('k', 255), MessageRules::idempotencyKey(str_repeat('k', 255)));
        foreach ([str_repeat('k', 256), 'with space', "tab\tkey", 'nøgle'] as $bad) {
            self::assertSame(['/idempotency_key', 'format'], $this->firstError(static fn () => MessageRules::idempotencyKey($bad)), $bad);
        }
    }

    /** @return array{0: string, 1: string} the pointer and code of the first error */
    private function firstError(callable $fn): array
    {
        try {
            $fn();
        } catch (Failure $f) {
            if ($f->status === 422 && isset($f->extra['errors'][0])) {
                return [(string) $f->extra['errors'][0]['pointer'], (string) $f->extra['errors'][0]['code']];
            }
            return [(string) ($f->extra['errors'][0]['pointer'] ?? ''), $f->errorCode];
        }
        self::fail('Expected a refusal.');
    }
}
