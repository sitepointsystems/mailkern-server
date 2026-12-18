<?php

declare(strict_types=1);

namespace Mailkern\Feedback;

/**
 * One provider event in Mailkern's terms. Copied from HeySender (Delivery/Feedback/NormalizedEvent, commit
 * 8e7b90f) without the open, click and unsubscribe types and the bot flag: Mailkern subscribes to neither
 * opens nor clicks (SesProvider::EVENT_TYPES). The dedupe key is derived from the event itself, so a
 * redelivered or replayed notification maps to the same ledger row.
 */
final readonly class NormalizedEvent
{
    public const array TYPES = ['accepted', 'delivered', 'delayed', 'soft_bounce', 'hard_bounce', 'rejected', 'complained', 'rendering_failed'];

    /** @param array<string, mixed> $detail */
    public function __construct(
        public string $type,
        public string $dedupeKey,
        public \DateTimeImmutable $occurredAt,
        public ?string $providerMessageId,
        public ?string $messagePublicId,
        public array $detail = [],
    ) {
        if (!in_array($type, self::TYPES, true)) {
            throw new \InvalidArgumentException("Unknown normalized event type '$type'.");
        }
    }
}
