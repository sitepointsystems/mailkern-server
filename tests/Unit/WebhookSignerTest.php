<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Webhooks\WebhookEvents;
use Mailkern\Webhooks\WebhookSigner;
use PHPUnit\Framework\TestCase;

/**
 * Copied from HeySender (tests/Unit/WebhookSignerTest, commit 8e7b90f): Mailkern's header names, tenant_id for
 * workspace_id, and Mailkern's event catalog with the mapping from timeline and SES events.
 */
final class WebhookSignerTest extends TestCase
{
    public function testBodyIsCanonicalAndStable(): void
    {
        $a = WebhookSigner::body('evt_1', 'message.delivered', '2026-12-04T09:00:00+00:00', 'tnt_1', ['to' => 'a@example.com']);
        $b = WebhookSigner::body('evt_1', 'message.delivered', '2026-12-04T09:00:00+00:00', 'tnt_1', ['to' => 'a@example.com']);
        self::assertSame($a, $b);
        $decoded = json_decode($a, true);
        self::assertSame(['id', 'type', 'version', 'created_at', 'tenant_id', 'data'], array_keys($decoded));
        self::assertSame(WebhookEvents::VERSION, $decoded['version']);
    }

    public function testSignatureVerifiesAndRejectsTamperingAndReplay(): void
    {
        $secret = 'whsec_test';
        $body = '{"id":"evt_1"}';
        $headers = WebhookSigner::headers('evt_1', 'message.delivered', 1_700_000_000, $body, [$secret]);
        self::assertSame(['Content-Type', 'User-Agent', 'Mailkern-Event-Id', 'Mailkern-Event-Type', 'Mailkern-Timestamp', 'Mailkern-Signature'], array_keys($headers));
        self::assertStringStartsWith('v1=', $headers['Mailkern-Signature']);
        self::assertSame('v1=' . hash_hmac('sha256', '1700000000.' . $body, $secret), $headers['Mailkern-Signature'], 'HMAC-SHA256 over "<timestamp>.<body>", as the README tells receivers.');
        self::assertTrue(WebhookSigner::verify($secret, '1700000000', $body, $headers['Mailkern-Signature'], 300, 1_700_000_100));
        self::assertFalse(WebhookSigner::verify('other', '1700000000', $body, $headers['Mailkern-Signature'], 300, 1_700_000_100), 'wrong secret');
        self::assertFalse(WebhookSigner::verify($secret, '1700000000', '{"id":"evt_2"}', $headers['Mailkern-Signature'], 300, 1_700_000_100), 'tampered body');
        self::assertFalse(WebhookSigner::verify($secret, '1700000001', $body, $headers['Mailkern-Signature'], 300, 1_700_000_100), 'timestamp not covered');
        self::assertFalse(WebhookSigner::verify($secret, '1700000000', $body, $headers['Mailkern-Signature'], 300, 1_700_001_000), 'outside tolerance');
        self::assertFalse(WebhookSigner::verify($secret, 'abc', $body, $headers['Mailkern-Signature'], 300, 1_700_000_100), 'non numeric timestamp');
    }

    public function testRotationOverlapCarriesTwoEntries(): void
    {
        $body = '{}';
        $headers = WebhookSigner::headers('evt_1', 'x', 1_700_000_000, $body, ['new', 'old']);
        self::assertCount(2, explode(',', $headers['Mailkern-Signature']));
        self::assertTrue(WebhookSigner::verify('new', '1700000000', $body, $headers['Mailkern-Signature'], 300, 1_700_000_000));
        self::assertTrue(WebhookSigner::verify('old', '1700000000', $body, $headers['Mailkern-Signature'], 300, 1_700_000_000));
    }

    public function testEventCatalogSubscriptions(): void
    {
        self::assertTrue(WebhookEvents::isValidSubscription('*'));
        self::assertTrue(WebhookEvents::isValidSubscription('message.*'));
        self::assertTrue(WebhookEvents::isValidSubscription('message.hard_bounced'));
        self::assertFalse(WebhookEvents::isValidSubscription('contact.*'));
        self::assertFalse(WebhookEvents::isValidSubscription('message.exploded'));
        self::assertTrue(WebhookEvents::matches(['message.*'], 'message.delivered'));
        self::assertFalse(WebhookEvents::matches(['message.*'], 'webhook.test'));
        self::assertTrue(WebhookEvents::matches(['*'], 'anything.at_all'));
        self::assertCount(12, WebhookEvents::all());
    }

    public function testWhatATenantHearsAbout(): void
    {
        foreach (['accepted', 'rejected', 'failed', 'suppressed', 'cancelled'] as $step) {
            self::assertSame("message.$step", WebhookEvents::forDispatch($step));
        }
        foreach (['queued', 'deferred', 'held', 'requeued', 'rescheduled', 'timeout'] as $internal) {
            self::assertNull(WebhookEvents::forDispatch($internal), "$internal is internal");
        }
        self::assertSame(
            ['delivered' => 'message.delivered', 'delayed' => 'message.delayed', 'soft_bounce' => 'message.soft_bounced', 'hard_bounce' => 'message.hard_bounced', 'complained' => 'message.complained', 'rejected' => 'message.rejected', 'rendering_failed' => 'message.rendering_failed', 'accepted' => null],
            array_combine(
                ['delivered', 'delayed', 'soft_bounce', 'hard_bounce', 'complained', 'rejected', 'rendering_failed', 'accepted'],
                array_map(WebhookEvents::forFeedback(...), ['delivered', 'delayed', 'soft_bounce', 'hard_bounce', 'complained', 'rejected', 'rendering_failed', 'accepted']),
            ),
        );
        foreach ([...array_map(WebhookEvents::forDispatch(...), ['accepted', 'rejected', 'failed', 'suppressed', 'cancelled']), ...array_filter(array_map(WebhookEvents::forFeedback(...), ['delivered', 'delayed', 'soft_bounce', 'hard_bounce', 'complained', 'rejected', 'rendering_failed']))] as $type) {
            self::assertContains($type, WebhookEvents::all(), 'Every published type is in the catalog.');
        }
    }
}
