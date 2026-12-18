<?php

declare(strict_types=1);

namespace Mailkern\Feedback;

use Mailkern\Db\Connection;
use Mailkern\Db\Page;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Ids;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Shared\Crypto\Encryptor;

/**
 * The SQL of provider_raw_events. The payload is stored encrypted with the row's public id as context (it
 * carries recipient addresses) and decrypted here only, for get(). Rows are appended and never deleted here:
 * only the processing outcome moves (finish, markReplayed). Erasing the tenant cascades them, erasing the
 * connection detaches them (foreign keys).
 */
final class RawEventRepository
{
    private const string SELECT = 'SELECT r.*, t.public_id AS tenant_public_id, t.name AS tenant_name, c.public_id AS connection_public_id, c.name AS connection_name'
        . ' FROM provider_raw_events r JOIN tenants t ON t.id = r.tenant_id LEFT JOIN ses_connections c ON c.id = r.ses_connection_id';

    public function __construct(private readonly Connection $db, private readonly Clock $clock, private readonly Encryptor $encryptor)
    {
    }

    public static function checksum(string $connectionPublicId, string $snsMessageId): string
    {
        return hash('sha256', 'sns|' . $connectionPublicId . '|' . $snsMessageId);
    }

    /** @return array{id: int, state: string}|null */
    public function stateByChecksum(string $checksum): ?array
    {
        $row = $this->db->row('SELECT id, state FROM provider_raw_events WHERE checksum = ?', [$checksum]);
        return $row === null ? null : ['id' => (int) $row['id'], 'state' => (string) $row['state']];
    }

    /** Store a verified SNS message as received; returns the row id. */
    public function add(int $tenantId, int $connectionId, string $checksum, string $snsMessageId, string $snsType, string $topicArn, ?string $eventType, ?string $providerMessageId, string $body): int
    {
        $publicId = Ids::make(RawEvent::PREFIX, $this->clock->now());
        return $this->db->insert('provider_raw_events', [
            'public_id' => $publicId,
            'tenant_id' => $tenantId,
            'ses_connection_id' => $connectionId,
            'provider' => 'ses',
            'checksum' => $checksum,
            'sns_message_id' => mb_substr($snsMessageId, 0, 100),
            'sns_type' => mb_substr($snsType, 0, 40),
            'topic_arn' => mb_substr($topicArn, 0, 256),
            'event_type' => $eventType === null ? null : mb_substr($eventType, 0, 40),
            'provider_message_id' => $providerMessageId === null ? null : mb_substr($providerMessageId, 0, 255),
            'payload_encrypted' => $this->encryptor->encrypt($body, $publicId),
            'size_bytes' => strlen($body),
            'state' => 'received',
            'received_at' => $this->db->now(),
        ]);
    }

    public function finish(int $id, string $state, ?string $note): void
    {
        $this->db->update('provider_raw_events', ['state' => $state, 'note' => $note === null ? null : mb_substr($note, 0, 500), 'processed_at' => $this->db->now()], ['id' => $id]);
    }

    public function markReplayed(int $id): void
    {
        $this->db->execute('UPDATE provider_raw_events SET replays = replays + 1, last_replayed_at = ? WHERE id = ?', [$this->db->now(), $id]);
    }

    public function byId(int $id, bool $withPayload = false): ?RawEvent
    {
        $row = $this->db->row(self::SELECT . ' WHERE r.id = ?', [$id]);
        return $row === null ? null : $this->hydrate($row, $withPayload);
    }

    public function find(string $publicId, bool $withPayload = false): ?RawEvent
    {
        $row = $this->db->row(self::SELECT . ' WHERE r.public_id = ?', [$publicId]);
        return $row === null ? null : $this->hydrate($row, $withPayload);
    }

    /** The body exactly as received. */
    public function payload(int $id): string
    {
        $row = $this->db->row('SELECT public_id, payload_encrypted FROM provider_raw_events WHERE id = ?', [$id]) ?? throw new \RuntimeException('Raw event not found.');
        return $this->encryptor->decrypt((string) $row['payload_encrypted'], (string) $row['public_id']);
    }

    /**
     * Newest first. Search matches the raw event's id, the SNS message id and the id SES gave the message.
     *
     * @return Page<RawEvent>
     */
    public function list(int $limit, ?string $cursor, ?string $state, ?int $tenantId, ?int $connectionId, string $search): Page
    {
        $where = [];
        $params = [];
        if ($state !== null) {
            $where[] = 'r.state = ?';
            $params[] = $state;
        }
        if ($tenantId !== null) {
            $where[] = 'r.tenant_id = ?';
            $params[] = $tenantId;
        }
        if ($connectionId !== null) {
            $where[] = 'r.ses_connection_id = ?';
            $params[] = $connectionId;
        }
        if ($search !== '') {
            $where[] = '(r.public_id = ? OR r.sns_message_id = ? OR r.provider_message_id = ?)';
            array_push($params, $search, $search, $search);
        }
        if ($cursor !== null) {
            $where[] = 'r.public_id < ?';
            $params[] = $cursor;
        }
        $rows = $this->db->rows(self::SELECT . ($where === [] ? '' : ' WHERE ' . implode(' AND ', $where)) . ' ORDER BY r.public_id DESC LIMIT ' . ($limit + 1), $params);
        $next = null;
        if (count($rows) > $limit) {
            array_pop($rows);
            $next = (string) $rows[count($rows) - 1]['public_id'];
        }
        return new Page(array_map(fn (array $r): RawEvent => $this->hydrate($r, false), $rows), $next);
    }

    public function countOfConnection(int $connectionId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM provider_raw_events WHERE ses_connection_id = ?', [$connectionId]);
    }

    public function countOfTenant(int $tenantId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM provider_raw_events WHERE tenant_id = ?', [$tenantId]);
    }

    /** @param array<string, mixed> $row */
    private function hydrate(array $row, bool $withPayload): RawEvent
    {
        $payload = null;
        if ($withPayload) {
            try {
                $payload = $this->encryptor->decrypt((string) $row['payload_encrypted'], (string) $row['public_id']);
            } catch (CryptoException) {
                $payload = null;
            }
        }
        return RawEvent::fromRow($row, $payload);
    }
}
