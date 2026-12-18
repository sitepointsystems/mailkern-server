<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Feedback\AnomalyGuard;
use Mailkern\Feedback\FeedbackProcessor;
use Mailkern\Feedback\NormalizedEvent;
use Mailkern\Feedback\SesEventNormalizer;
use Mailkern\Messages\Message;
use Mailkern\Tests\Fakes\FakeSns;
use PHPUnit\Framework\TestCase;

/**
 * SES records into Mailkern events (HeySender's DeliverySesNormalizerTest, commit 8e7b90f), the ranks the
 * processor moves messages by, and the guard's thresholds as a pure rule.
 */
final class SesEventNormalizerTest extends TestCase
{
    public function testEveryEventTypeMapsToOneNormalizedEvent(): void
    {
        $normalizer = new SesEventNormalizer();
        $expected = ['Send' => 'accepted', 'Delivery' => 'delivered', 'Bounce' => 'hard_bounce', 'Complaint' => 'complained', 'DeliveryDelay' => 'delayed', 'Reject' => 'rejected', 'RenderingFailure' => 'rendering_failed'];
        foreach ($expected as $sesType => $type) {
            $events = $normalizer->normalize(FakeSns::sesEvent($sesType, 'ses-1', 'msg_01M8ZX4RV6C5930JHQVXGA5M32'));
            self::assertCount(1, $events, $sesType);
            self::assertSame($type, $events[0]->type, $sesType);
            self::assertSame('ses-1', $events[0]->providerMessageId);
            self::assertSame('msg_01M8ZX4RV6C5930JHQVXGA5M32', $events[0]->messagePublicId);
        }
        $soft = $normalizer->normalize(FakeSns::softBounce('ses-2', null))[0];
        self::assertSame(['soft_bounce', 'Transient', 'MailboxFull'], [$soft->type, $soft->detail['bounce_type'], $soft->detail['bounce_subtype']]);
        self::assertSame('smtp; 452 4.2.2 mailbox full', $soft->detail['recipients'][0]['diagnostic']);
        self::assertSame('2026-12-03 12:00:02', $normalizer->normalize(FakeSns::sesEvent('Delivery', 'ses-3', null))[0]->occurredAt->format('Y-m-d H:i:s'));
        // Classic SES notifications (notificationType) map the same way.
        self::assertSame('complained', $normalizer->normalize(['notificationType' => 'Complaint', 'mail' => ['messageId' => 'x'], 'complaint' => ['feedbackId' => 'f']])[0]->type);
        // Opens and clicks are never subscribed to and never mapped; unknown types give nothing.
        self::assertSame([], $normalizer->normalize(['eventType' => 'Open', 'mail' => ['messageId' => 'x']]));
        self::assertSame([], $normalizer->normalize(['eventType' => 'Click', 'mail' => ['messageId' => 'x']]));
        self::assertSame([], $normalizer->normalize(['something' => 'else']));
        self::assertSame([], $normalizer->normalize(['eventType' => ['not', 'a', 'string'], 'mail' => 'not an array']));
    }

    public function testRedeliveredNotificationKeepsItsDedupeKey(): void
    {
        $normalizer = new SesEventNormalizer();
        $bounce = FakeSns::sesEvent('Bounce', 'ses-1', null);
        self::assertSame($normalizer->normalize($bounce)[0]->dedupeKey, $normalizer->normalize($bounce)[0]->dedupeKey);
        self::assertSame(64, strlen($normalizer->normalize($bounce)[0]->dedupeKey));
        // Another bounce of the same message (another feedback id) is another event.
        self::assertNotSame($normalizer->normalize($bounce)[0]->dedupeKey, $normalizer->normalize(FakeSns::sesEvent('Bounce', 'ses-1', null, 'reader@example.org', ['bounce' => ['feedbackId' => 'other']]))[0]->dedupeKey);
        self::assertNotSame($normalizer->normalize(FakeSns::sesEvent('Delivery', 'ses-1', null))[0]->dedupeKey, $normalizer->normalize(FakeSns::sesEvent('Delivery', 'ses-2', null))[0]->dedupeKey);
    }

    public function testEveryFeedbackStateIsAMessageStateAndRanksAboveSending(): void
    {
        foreach (FeedbackProcessor::STATE_FOR as $type => $state) {
            self::assertContains($type, NormalizedEvent::TYPES);
            self::assertContains($state, Message::STATES);
            self::assertArrayHasKey($state, Message::STATE_LABELS);
            self::assertGreaterThan(FeedbackProcessor::RANK['sending'], FeedbackProcessor::RANK[$state]);
        }
        self::assertGreaterThan(FeedbackProcessor::RANK['delivered'], FeedbackProcessor::RANK['complained']);
        self::assertGreaterThan(FeedbackProcessor::RANK['soft_bounced'], FeedbackProcessor::RANK['delivered']);
        foreach (['preparing', 'suppressed', 'cancelled'] as $never) {
            self::assertArrayNotHasKey($never, FeedbackProcessor::RANK, "$never never moves");
        }
        $this->expectException(\InvalidArgumentException::class);
        new NormalizedEvent('opened', 'k', new \DateTimeImmutable(), null, null);
    }

    /** HeySender: testComplaintRateUsesStricterLimitAndSmallSamplesNeverPause. */
    public function testComplaintRateUsesStricterLimitAndSmallSamplesNeverPause(): void
    {
        $health = static fn (int $sent, int $complained, int $bounced): array => ['sent' => $sent, 'complaint_rate' => round($complained / max(1, $sent), 5), 'hard_bounce_rate' => round($bounced / max(1, $sent), 5)];
        self::assertNull(AnomalyGuard::reasonToPause($health(49, 49, 49)), 'fewer than 50 messages never pause');
        self::assertNull(AnomalyGuard::reasonToPause($health(1000, 1, 0)), '0.1 % is the limit, not over it');
        self::assertStringContainsString('complaint rate was 0.20%', (string) AnomalyGuard::reasonToPause($health(1000, 2, 0)));
        self::assertNull(AnomalyGuard::reasonToPause($health(1000, 0, 50)), '5 % is the limit, not over it');
        self::assertStringContainsString('hard bounce rate was 5.1%', (string) AnomalyGuard::reasonToPause($health(1000, 0, 51)));
        self::assertStringContainsString('complaint rate', (string) AnomalyGuard::reasonToPause($health(1000, 2, 60)), 'complaints are named first: the stricter limit');
    }
}
