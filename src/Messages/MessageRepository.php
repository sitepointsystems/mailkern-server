<?php

declare(strict_types=1);

namespace Mailkern\Messages;

use Mailkern\Db\Connection;
use Mailkern\Db\ResourceRepository;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Ids;
use Mailkern\Kernel\Json;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Shared\Crypto\Encryptor;
use Mailkern\Kernel\Time;
use Mailkern\Shared\Outbox\Outbox;
use Mailkern\Tenancy\Actor;
use Mailkern\Webhooks\WebhookEvents;

/**
 * The SQL of messages, their bodies, attempts and events. The recipient and the body are never stored in
 * clear: both are encrypted with their row's public id as context, and only this class (and the dispatcher,
 * through it) decrypts them.
 *
 * @extends ResourceRepository<Message>
 */
final class MessageRepository extends ResourceRepository
{
    public const string PREFIX = 'msg';
    public const string BODY_PREFIX = 'sub';
    /** Events that come before a provider call when both carry the same millisecond in the timeline. */
    private const array EVENTS_BEFORE_A_CALL = ['queued', 'rescheduled', 'held', 'requeued'];

    public function __construct(Connection $db, Clock $clock, private readonly Encryptor $encryptor)
    {
        parent::__construct($db, $clock);
    }

    protected function table(): string
    {
        return 'messages';
    }

    protected function prefix(): string
    {
        return self::PREFIX;
    }

    protected function tenantScoped(): bool
    {
        return true;
    }

    /** Free text matches the subject, the from address, the reason and the ids; a recipient is matched exactly by its hash (the service). */
    protected function searchColumns(): array
    {
        return ['subject', 'from_email', 'reason', 'public_id', 'submission_id'];
    }

    protected function source(): string
    {
        return '(SELECT m.*, b.public_id AS submission_id, b.size_bytes, b.idempotency_key AS body_idempotency_key, d.public_id AS domain_public_id'
            . ' FROM messages m JOIN message_bodies b ON b.id = m.body_id LEFT JOIN sending_domains d ON d.id = m.sending_domain_id) AS src';
    }

    protected function hydrate(array $row): object
    {
        $to = null;
        if ((string) $row['to_email_encrypted'] !== '') {
            try {
                $to = $this->encryptor->decrypt((string) $row['to_email_encrypted'], (string) $row['public_id']);
            } catch (CryptoException) {
                $to = null;
            }
        }
        return Message::fromRow($row, $to);
    }

    public function byId(int $id): ?Message
    {
        $row = $this->db->row("SELECT * FROM {$this->source()} WHERE id = ?", [$id]);
        return $row === null ? null : $this->hydrate($row);
    }

    /** A new submission id, made before the MIME so its Message-ID can carry it. */
    public function newSubmissionId(): string
    {
        return Ids::make(self::BODY_PREFIX, $this->clock->now());
    }

    /**
     * Stores a submission's MIME once, encrypted with the body's own public id as context.
     *
     * @return array{id: int, public_id: string}
     */
    public function addBody(string $publicId, int $tenantId, ?string $idempotencyKey, string $requestHash, string $mime, string $messageIdHeader): array
    {
        $id = $this->db->insert('message_bodies', [
            'public_id' => $publicId,
            'tenant_id' => $tenantId,
            'idempotency_key' => $idempotencyKey,
            'request_hash' => $requestHash,
            'mime_encrypted' => $this->encryptor->encrypt($mime, $publicId),
            'size_bytes' => strlen($mime),
            'message_id_header' => mb_substr($messageIdHeader, 0, 255),
            'created_at' => $this->db->now(),
        ]);
        return ['id' => $id, 'public_id' => $publicId];
    }

    /** @return array{id: int, public_id: string, request_hash: string}|null */
    public function bodyByIdempotencyKey(int $tenantId, string $key): ?array
    {
        $row = $this->db->row('SELECT id, public_id, request_hash FROM message_bodies WHERE tenant_id = ? AND idempotency_key = ?', [$tenantId, $key]);
        return $row === null ? null : ['id' => (int) $row['id'], 'public_id' => (string) $row['public_id'], 'request_hash' => (string) $row['request_hash']];
    }

    /** The submission's MIME in clear, for the dispatcher. */
    public function bodyMime(int $bodyId): string
    {
        $row = $this->db->row('SELECT public_id, mime_encrypted FROM message_bodies WHERE id = ?', [$bodyId]) ?? throw new \RuntimeException("Message body $bodyId is missing.");
        return $this->encryptor->decrypt((string) $row['mime_encrypted'], (string) $row['public_id']);
    }

    /**
     * One recipient of a submission; the address is sealed to the new row's public id in the same transaction. $toHash
     * and $toDomainHash are the keyed hashes of the canonical address and of its domain (#872), for the search.
     * $expiryNotice marks the mail server's expiry notice (#1779).
     */
    public function addMessage(int $tenantId, int $bodyId, ?int $domainId, ?int $connectionId, string $from, string $to, string $toHash, string $toDomainHash, string $subject, array $tags, string $state, ?string $reason, ?string $scheduledAt, Actor $actor, bool $expiryNotice = false): Message
    {
        $created = $this->create([
            'body_id' => $bodyId,
            'sending_domain_id' => $domainId,
            'ses_connection_id' => $connectionId,
            'from_email' => $from,
            'to_email_encrypted' => '',
            'to_email_hash' => $toHash,
            'to_domain_hash' => $toDomainHash,
            'subject' => mb_substr($subject, 0, 998),
            'tags' => $tags === [] ? null : Json::encode($tags),
            'expiry_notice' => $expiryNotice ? 1 : 0,
            'state' => $state,
            'reason' => $reason,
            'scheduled_at' => $scheduledAt,
        ], $actor, $tenantId);
        $this->db->update('messages', ['to_email_encrypted' => $this->encryptor->encrypt($to, $created->publicId)], ['id' => $created->id]);
        return $this->byId($created->id) ?? throw new \LogicException('Inserted message not found.');
    }

    /** @return list<Message> every message of a submission, oldest first */
    public function ofBody(int $bodyId): array
    {
        $rows = $this->db->rows("SELECT * FROM {$this->source()} WHERE body_id = ? ORDER BY id", [$bodyId]);
        return array_map(fn (array $r): Message => $this->hydrate($r), $rows);
    }

    /** How many other messages share this body. */
    public function othersOnBody(int $bodyId, int $exceptMessageId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE body_id = ? AND id <> ?', [$bodyId, $exceptMessageId]);
    }

    public function deleteBody(int $bodyId): void
    {
        $this->db->execute('DELETE FROM message_bodies WHERE id = ?', [$bodyId]);
    }

    /**
     * An append-only event of the message's timeline. The steps a tenant hears about (WebhookEvents::forDispatch:
     * accepted, rejected, failed, suppressed, cancelled) are published to the outbox in the same transaction,
     * for the tenant's webhook endpoints (slice 9).
     *
     * @param array<string, mixed> $detail
     */
    public function addEvent(int $tenantId, int $messageId, string $type, array $detail = []): void
    {
        $now = $this->db->now();
        $this->db->insert('delivery_events', [
            'tenant_id' => $tenantId,
            'message_id' => $messageId,
            'type' => $type,
            'detail' => $detail === [] ? null : Json::encode($detail),
            'occurred_at' => $now,
        ]);
        $webhook = WebhookEvents::forDispatch($type);
        if ($webhook !== null) {
            $this->publish($tenantId, $messageId, $webhook, $now, $detail);
        }
    }

    /**
     * Publish what happened to a message to the outbox (the webhooks' source). The payload holds no address:
     * the delivery reads the recipient from the message when it is built.
     *
     * @param array<string, mixed> $detail
     */
    public function publish(int $tenantId, int $messageId, string $eventType, string $occurredAt, array $detail): void
    {
        $publicId = (string) $this->db->value('SELECT public_id FROM messages WHERE id = ?', [$messageId]);
        (new Outbox($this->db, $this->clock))->publish($tenantId, $eventType, 'message', $publicId, [
            'occurred_at' => Time::api($occurredAt),
            'detail' => (object) $detail,
        ], $messageId);
    }

    /**
     * The message's provider calls and events, in the order they happened.
     *
     * @return list<array{kind: string, type: string, at: string, attempt: ?int, error_category: ?string, detail: array<string, mixed>}>
     */
    public function timeline(int $messageId): array
    {
        $all = [];
        foreach ($this->db->rows('SELECT * FROM delivery_attempts WHERE message_id = ? ORDER BY attempt', [$messageId]) as $a) {
            $all[] = [
                'kind' => 'attempt',
                'type' => 'attempt_' . $a['state'],
                'at' => (string) $a['started_at'],
                'attempt' => (int) $a['attempt'],
                'error_category' => $a['error_category'] === null ? null : (string) $a['error_category'],
                'detail' => array_filter([
                    'provider_message_id' => $a['provider_message_id'],
                    'diagnostic' => $a['diagnostic'],
                    'finished_at' => $a['finished_at'],
                ], static fn (mixed $v): bool => $v !== null),
                'order' => 0,
            ];
        }
        foreach ($this->db->rows('SELECT * FROM delivery_events WHERE message_id = ? ORDER BY occurred_at, id', [$messageId]) as $e) {
            $detail = $e['detail'] === null ? [] : json_decode((string) $e['detail'], true);
            $all[] = [
                'kind' => 'event',
                'type' => (string) $e['type'],
                'at' => (string) $e['occurred_at'],
                'attempt' => null,
                'error_category' => null,
                'detail' => is_array($detail) ? $detail : [],
                'order' => in_array((string) $e['type'], self::EVENTS_BEFORE_A_CALL, true) ? -1 : 1,
            ];
        }
        // Rows of one millisecond: what led up to a call (queued, held…) comes before it, what it caused after.
        // usort is stable, so each table keeps its own order within a rank.
        usort($all, static fn (array $a, array $b): int => [$a['at'], $a['order']] <=> [$b['at'], $b['order']]);
        return array_map(static function (array $item): array {
            unset($item['order']);
            return $item;
        }, $all);
    }

    /** @return array{attempts: int, events: int, webhook_deliveries: int} */
    public function evidenceCounts(int $messageId): array
    {
        return [
            'attempts' => (int) $this->db->value('SELECT COUNT(*) FROM delivery_attempts WHERE message_id = ?', [$messageId]),
            'events' => (int) $this->db->value('SELECT COUNT(*) FROM delivery_events WHERE message_id = ?', [$messageId]),
            'webhook_deliveries' => (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries WHERE message_id = ?', [$messageId]),
        ];
    }

    /** Messages of the tenant that SES may be handling right now (claimed or in the call). */
    public function countSendingOfTenant(int $tenantId): int
    {
        return (int) $this->db->value("SELECT COUNT(*) FROM messages WHERE tenant_id = ? AND state IN ('preparing','sending')", [$tenantId]);
    }

    public function countOfTenant(int $tenantId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE tenant_id = ?', [$tenantId]);
    }

    /** Messages of a domain that may still go out (queued, preparing or sending), deleted ones included. */
    public function countInFlightOfDomain(int $domainId): int
    {
        return (int) $this->db->value("SELECT COUNT(*) FROM messages WHERE sending_domain_id = ? AND state IN ('queued','preparing','sending')", [$domainId]);
    }

    public function countOfDomain(int $domainId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE sending_domain_id = ?', [$domainId]);
    }

    public function countOfConnection(int $connectionId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE ses_connection_id = ?', [$connectionId]);
    }
}
