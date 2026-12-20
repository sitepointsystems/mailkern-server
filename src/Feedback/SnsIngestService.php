<?php

declare(strict_types=1);

namespace Mailkern\Feedback;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Logger;
use Mailkern\Tenancy\Actor;

/**
 * The SES feedback endpoint behind POST /v1/feedback/ses/{feedback_token}, and the operators' replay. Adapted
 * from HeySender (Delivery/Feedback/SnsIngestService, commit 8e7b90f). Order of operations:
 *
 *  1. refuse a body over 1 MiB (413) before anything else;
 *  2. find the live connection of a live tenant by its unguessable token;
 *  3. verify the SNS signature and the certificate's host, and require the certificate to come from the
 *     topic's own region;
 *  4. require the topic to be the connection's own topic (sns_topic_arn), exactly;
 *  5. store the body as received, deduplicated per connection on the SNS MessageId;
 *  6. confirm a subscription (open the verified SubscribeURL), note an unsubscription, or normalize the SES
 *     record and apply each event (FeedbackProcessor).
 *
 * Steps 2 to 4 refuse with one neutral answer (NEUTRAL): an unknown token, a deleted connection or tenant,
 * a body that is not SNS, a bad signature and a foreign topic all look the same from outside, and none of
 * them is stored anywhere. A failure while applying leaves the row "failed" and answers 500, so SNS
 * redelivers; a redelivery of a received or failed row is applied again, any other is acknowledged as a
 * duplicate and changes nothing.
 */
final class SnsIngestService
{
    public const int MAX_BYTES = 1048576;
    public const array NEUTRAL = ['status' => 403, 'outcome' => 'not_accepted'];

    public function __construct(
        private readonly Connection $db,
        private readonly SnsVerifier $verifier,
        private readonly SnsHttp $http,
        private readonly SesEventNormalizer $normalizer,
        private readonly FeedbackProcessor $processor,
        private readonly RawEventRepository $raw,
        private readonly AuditLog $audit,
        private readonly Logger $logger,
    ) {
    }

    /** @return array{status: int, outcome: string} */
    public function handle(string $feedbackToken, string $body): array
    {
        if (strlen($body) > self::MAX_BYTES) {
            return ['status' => 413, 'outcome' => 'too_large'];
        }
        $connection = preg_match('/^[0-9a-f]{40}$/', $feedbackToken) === 1
            ? $this->db->row(
                'SELECT c.id, c.public_id, c.tenant_id, c.sns_topic_arn FROM ses_connections c JOIN tenants t ON t.id = c.tenant_id LEFT JOIN tenants tp ON tp.id = t.parent_tenant_id'
                . ' WHERE c.feedback_token = ? AND c.deleted_at IS NULL AND t.deleted_at IS NULL AND tp.deleted_at IS NULL',
                [$feedbackToken],
            )
            : null;
        if ($connection === null) {
            return self::NEUTRAL;
        }
        $message = json_decode($body, true, 32);
        if (!is_array($message) || !is_string($message['Type'] ?? null) || !is_string($message['MessageId'] ?? null) || !is_string($message['TopicArn'] ?? null)) {
            return self::NEUTRAL;
        }
        $topic = $message['TopicArn'];
        $expected = (string) ($connection['sns_topic_arn'] ?? '');
        $region = SnsVerifier::regionOfTopic($topic);
        if ($expected === '' || !hash_equals($expected, $topic) || $region === null || SnsVerifier::regionOfUrl(SnsVerifier::certUrl($message)) !== $region) {
            $this->logger->warning('SNS message for a foreign topic refused', ['connection' => $connection['public_id'], 'type' => $message['Type']]);
            return self::NEUTRAL;
        }
        if (!$this->verifier->verify($message)) {
            $this->logger->warning('SNS signature refused', ['connection' => $connection['public_id'], 'type' => $message['Type']]);
            return self::NEUTRAL;
        }

        $checksum = RawEventRepository::checksum((string) $connection['public_id'], $message['MessageId']);
        $existing = $this->raw->stateByChecksum($checksum);
        if ($existing !== null && !in_array($existing['state'], ['received', 'failed'], true)) {
            return ['status' => 200, 'outcome' => 'duplicate'];
        }
        $record = $message['Type'] === 'Notification' ? json_decode(is_string($message['Message'] ?? null) ? $message['Message'] : '', true, 64) : null;
        $record = is_array($record) ? $record : null;
        $rawId = $existing['id'] ?? $this->raw->add(
            (int) $connection['tenant_id'],
            (int) $connection['id'],
            $checksum,
            $message['MessageId'],
            $message['Type'],
            $topic,
            self::eventType($record),
            isset($record['mail']['messageId']) && is_scalar($record['mail']['messageId']) ? (string) $record['mail']['messageId'] : null,
            $body,
        );
        try {
            $outcome = $this->process($rawId, $message, $record, $connection, false);
        } catch (\Throwable $e) {
            $this->raw->finish($rawId, 'failed', mb_substr(get_class($e) . ': ' . $e->getMessage(), 0, 500));
            $this->logger->error('SNS feedback processing failed', ['raw_event_id' => $rawId, 'exception' => $e]);
            return ['status' => 500, 'outcome' => 'failed'];
        }
        return ['status' => 200, 'outcome' => $outcome];
    }

    /**
     * Applies a stored notification again (an operator's replay of an unmatched, failed or stuck event). The
     * body was verified when it arrived and is read back exactly as stored. Subscription messages are not
     * replayed. Events already applied are recognised by their dedupe key and change nothing.
     */
    public function replay(Actor $actor, string $publicId): RawEvent
    {
        $event = $this->raw->find($publicId) ?? throw Failure::notFound('raw event');
        if (!$event->replayable()) {
            throw Failure::conflict('not_replayable', $event->snsType !== 'Notification'
                ? 'Only notifications are replayed; a subscription message is not applied twice.'
                : 'Only received, unmatched and failed events are replayed; this one is ' . $event->state . '.');
        }
        $connection = $event->connectionId === null ? null : $this->db->row('SELECT id, public_id, tenant_id, sns_topic_arn FROM ses_connections WHERE id = ?', [$event->connectionId]);
        $this->raw->markReplayed($event->id);
        $message = json_decode($this->raw->payload($event->id), true, 32);
        if ($connection === null || !is_array($message)) {
            $this->raw->finish($event->id, 'ignored', 'The connection was erased or the payload is unreadable.');
        } else {
            $record = json_decode(is_string($message['Message'] ?? null) ? $message['Message'] : '', true, 64);
            try {
                $this->process($event->id, $message, is_array($record) ? $record : null, $connection, true);
            } catch (\Throwable $e) {
                $this->raw->finish($event->id, 'failed', mb_substr(get_class($e) . ': ' . $e->getMessage(), 0, 500));
                $this->logger->error('SNS feedback replay failed', ['raw_event_id' => $event->id, 'exception' => $e]);
            }
        }
        $after = $this->raw->byId($event->id) ?? throw Failure::notFound('raw event');
        $this->audit->record($actor, $after->tenantId, 'raw_event.replayed', 'raw_event', $after->publicId, ['from' => $event->state, 'to' => $after->state]);
        return $after;
    }

    /**
     * @param array<string, mixed> $message the SNS envelope
     * @param array<string, mixed>|null $record the SES record inside a notification
     * @param array<string, mixed> $connection
     */
    private function process(int $rawId, array $message, ?array $record, array $connection, bool $replay): string
    {
        $type = (string) $message['Type'];
        $connectionId = (int) $connection['id'];
        if ($type === 'SubscriptionConfirmation') {
            $url = (string) ($message['SubscribeURL'] ?? '');
            if (!SnsVerifier::isAwsUrl($url) || SnsVerifier::regionOfUrl($url) !== SnsVerifier::regionOfTopic((string) $message['TopicArn'])) {
                $this->raw->finish($rawId, 'ignored', 'The SubscribeURL is not an Amazon SNS address of the topic\'s region.');
                return 'ignored';
            }
            $this->http->confirmSubscription($url);
            $this->db->execute('UPDATE ses_connections SET feedback_confirmed_at = ?, updated_at = ? WHERE id = ?', [$this->db->now(), $this->db->now(), $connectionId]);
            $this->raw->finish($rawId, 'processed', 'Subscription confirmed.');
            return 'subscription_confirmed';
        }
        if ($type === 'UnsubscribeConfirmation') {
            $this->db->execute(
                'UPDATE ses_connections SET feedback_subscription_arn = NULL, feedback_subscribed_at = NULL, feedback_endpoint = NULL, feedback_confirmed_at = NULL, last_error = ?, updated_at = ? WHERE id = ?',
                ['The SNS subscription to Mailkern was removed. Mailkern subscribes again at the next check.', $this->db->now(), $connectionId],
            );
            $this->raw->finish($rawId, 'processed', 'Unsubscribed from the topic.');
            return 'unsubscribed';
        }
        if ($record === null) {
            $this->raw->finish($rawId, 'ignored', 'The notification carries no SES record.');
            return 'ignored';
        }
        $events = $this->normalizer->normalize($record);
        if ($events === []) {
            $this->raw->finish($rawId, 'ignored', 'No event type Mailkern applies.');
            return 'ignored';
        }
        $matched = 0;
        $applied = 0;
        foreach ($events as $event) {
            $result = $this->processor->process($event, (int) $connection['tenant_id'], $connectionId);
            if ($result['status'] !== 'unmatched') {
                $matched++;
            }
            if ($result['status'] === 'processed') {
                $applied++;
            }
        }
        if ($matched === 0) {
            $this->raw->finish($rawId, 'unmatched', 'No message sent through this connection has the id SES reported.');
            return 'unmatched';
        }
        $this->raw->finish($rawId, 'processed', $applied === 0 ? 'Already applied before.' : null);
        return $replay && $applied === 0 ? 'duplicate' : 'processed';
    }

    /** @param array<string, mixed>|null $record */
    private static function eventType(?array $record): ?string
    {
        $kind = $record['eventType'] ?? $record['notificationType'] ?? null;
        return is_string($kind) && $kind !== '' ? $kind : null;
    }
}
