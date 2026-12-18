<?php

declare(strict_types=1);

namespace Mailkern\Feedback;

use Mailkern\Kernel\Time;

/**
 * One SNS message as Mailkern received it from a tenant's feedback topic (R10, append-only). The payload is
 * the request body byte for byte, decrypted only when someone reads the event; lists never carry it.
 *
 * States: received (stored, being applied), processed (applied to the ledger, or a subscription confirmed),
 * unmatched (signed and on the right topic, but about no message this connection sent), ignored (nothing to
 * apply: a test message, an unknown event type), failed (applying it failed; SNS redelivers, an operator may
 * replay it).
 */
final readonly class RawEvent
{
    public const string PREFIX = 'raw';
    public const array STATES = ['received', 'processed', 'unmatched', 'ignored', 'failed'];
    /** The states an operator may replay: applying the event again can still change something. */
    public const array REPLAYABLE = ['received', 'unmatched', 'failed'];
    public const array STATE_LABELS = ['received' => 'Received', 'processed' => 'Processed', 'unmatched' => 'Unmatched', 'ignored' => 'Ignored', 'failed' => 'Failed'];

    public function __construct(
        public int $id,
        public string $publicId,
        public int $tenantId,
        public string $tenantPublicId,
        public string $tenantName,
        public ?int $connectionId,
        public ?string $connectionPublicId,
        public ?string $connectionName,
        public string $provider,
        public string $snsMessageId,
        public string $snsType,
        public string $topicArn,
        public ?string $eventType,
        public ?string $providerMessageId,
        public int $sizeBytes,
        public string $state,
        public ?string $note,
        public string $receivedAt,
        public ?string $processedAt,
        public int $replays,
        public ?string $lastReplayedAt,
        public ?string $payload = null,
    ) {
    }

    /** @param array<string, mixed> $row a provider_raw_events row joined with its tenant and connection */
    public static function fromRow(array $row, ?string $payload = null): self
    {
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['tenant_id'],
            (string) $row['tenant_public_id'],
            (string) $row['tenant_name'],
            $row['ses_connection_id'] === null ? null : (int) $row['ses_connection_id'],
            $row['connection_public_id'] === null ? null : (string) $row['connection_public_id'],
            $row['connection_name'] === null ? null : (string) $row['connection_name'],
            (string) $row['provider'],
            (string) $row['sns_message_id'],
            (string) $row['sns_type'],
            (string) $row['topic_arn'],
            $row['event_type'] === null ? null : (string) $row['event_type'],
            $row['provider_message_id'] === null ? null : (string) $row['provider_message_id'],
            (int) $row['size_bytes'],
            (string) $row['state'],
            $row['note'] === null ? null : (string) $row['note'],
            (string) $row['received_at'],
            $row['processed_at'] === null ? null : (string) $row['processed_at'],
            (int) $row['replays'],
            $row['last_replayed_at'] === null ? null : (string) $row['last_replayed_at'],
            $payload,
        );
    }

    public function replayable(): bool
    {
        return in_array($this->state, self::REPLAYABLE, true) && $this->snsType === 'Notification';
    }

    /** @return array<string, mixed> */
    public function toApi(): array
    {
        $out = [
            'id' => $this->publicId,
            'object' => 'raw_event',
            'provider' => $this->provider,
            'tenant_id' => $this->tenantPublicId,
            'ses_connection_id' => $this->connectionPublicId,
            'sns_message_id' => $this->snsMessageId,
            'sns_type' => $this->snsType,
            'topic_arn' => $this->topicArn,
            'event_type' => $this->eventType,
            'provider_message_id' => $this->providerMessageId,
            'size_bytes' => $this->sizeBytes,
            'state' => $this->state,
            'note' => $this->note,
            'replayable' => $this->replayable(),
            'replays' => $this->replays,
            'received_at' => Time::api($this->receivedAt),
            'processed_at' => Time::api($this->processedAt),
            'last_replayed_at' => Time::api($this->lastReplayedAt),
        ];
        if ($this->payload !== null) {
            $out['payload'] = $this->payload;
        }
        return $out;
    }
}
