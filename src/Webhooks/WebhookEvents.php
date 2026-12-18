<?php

declare(strict_types=1);

namespace Mailkern\Webhooks;

/**
 * The catalog of event types a webhook endpoint may subscribe to, grouped by family. Copied from HeySender
 * (Integrations/Webhooks/WebhookEvents, commit 8e7b90f) with Mailkern's own catalog: what happens to a
 * message (slices 7 and 8) and the test event. The message types are named after the message's states.
 *
 * Which timeline event becomes which webhook event is forTimelineEvent(): the dispatcher's own steps
 * (queued, deferred, held, requeued, rescheduled, a timeout) are internal and send nothing, and SES's "Send"
 * report is not sent again because the dispatcher already reported the acceptance.
 */
final class WebhookEvents
{
    public const string VERSION = '2026-12-04';
    public const string TEST = 'webhook.test';

    /** Timeline event type (delivery_events.type) => webhook event type. */
    private const array FROM_DISPATCH = [
        'accepted' => 'message.accepted',
        'rejected' => 'message.rejected',
        'failed' => 'message.failed',
        'suppressed' => 'message.suppressed',
        'cancelled' => 'message.cancelled',
    ];

    /** Normalized SES event type (Feedback\NormalizedEvent) => webhook event type. */
    private const array FROM_FEEDBACK = [
        'delivered' => 'message.delivered',
        'delayed' => 'message.delayed',
        'soft_bounce' => 'message.soft_bounced',
        'hard_bounce' => 'message.hard_bounced',
        'complained' => 'message.complained',
        'rejected' => 'message.rejected',
        'rendering_failed' => 'message.rendering_failed',
    ];

    /** @return array<string, array<string, string>> family => [type => description] */
    public static function catalog(): array
    {
        return [
            'Messages' => [
                'message.accepted' => 'SES accepted a message',
                'message.delivered' => "SES delivered a message to the recipient's mail server",
                'message.delayed' => 'SES could not deliver yet and keeps trying',
                'message.soft_bounced' => 'A message bounced temporarily',
                'message.hard_bounced' => 'A message bounced permanently; the address is suppressed',
                'message.complained' => 'A recipient marked a message as spam; the address is suppressed',
                'message.rejected' => 'SES rejected a message',
                'message.rendering_failed' => 'SES could not render a message',
                'message.failed' => 'A message could not be sent after its retries',
                'message.suppressed' => 'A message was not sent because the address is suppressed',
                'message.cancelled' => 'A queued message was cancelled',
            ],
            'Webhooks' => [
                self::TEST => 'A test event sent from the endpoint',
            ],
        ];
    }

    /** @return list<string> every concrete event type */
    public static function all(): array
    {
        $out = [];
        foreach (self::catalog() as $types) {
            foreach ($types as $type => $_) {
                $out[] = $type;
            }
        }
        return $out;
    }

    /** A subscription entry is valid when it is "*", "family.*" for a known family prefix, or a concrete type. */
    public static function isValidSubscription(string $entry): bool
    {
        if ($entry === '*') {
            return true;
        }
        if (str_ends_with($entry, '.*')) {
            $prefix = substr($entry, 0, -1);
            foreach (self::all() as $type) {
                if (str_starts_with($type, $prefix)) {
                    return true;
                }
            }
            return false;
        }
        return in_array($entry, self::all(), true);
    }

    /** @param list<string> $subscriptions */
    public static function matches(array $subscriptions, string $eventType): bool
    {
        foreach ($subscriptions as $entry) {
            if ($entry === '*' || $entry === $eventType) {
                return true;
            }
            if (str_ends_with($entry, '.*') && str_starts_with($eventType, substr($entry, 0, -1))) {
                return true;
            }
        }
        return false;
    }

    /** The webhook event a step of the dispatcher sends, or null for an internal step. */
    public static function forDispatch(string $timelineType): ?string
    {
        return self::FROM_DISPATCH[$timelineType] ?? null;
    }

    /** The webhook event an SES report sends, or null ("accepted": the dispatcher reported it already). */
    public static function forFeedback(string $normalizedType): ?string
    {
        return self::FROM_FEEDBACK[$normalizedType] ?? null;
    }
}
