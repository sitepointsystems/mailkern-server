<?php

declare(strict_types=1);

namespace Mailkern\SesConnections;

use Mailkern\Db\ResourceRepository;

/** @extends ResourceRepository<SesConnection> */
final class SesConnectionRepository extends ResourceRepository
{
    public const string PREFIX = 'conn';

    protected function table(): string
    {
        return 'ses_connections';
    }

    protected function prefix(): string
    {
        return self::PREFIX;
    }

    protected function tenantScoped(): bool
    {
        return true;
    }

    protected function searchColumns(): array
    {
        return ['name', 'region', 'access_key_id', 'aws_account_id', 'public_id'];
    }

    protected function hydrate(array $row): object
    {
        return SesConnection::fromRow($row);
    }

    public function byId(int $id): ?SesConnection
    {
        $row = $this->db->row('SELECT * FROM ses_connections WHERE id = ?', [$id]);
        return $row === null ? null : SesConnection::fromRow($row);
    }

    /** Whether a live connection of the tenant other than $exceptId has this name. */
    public function liveNameTaken(int $tenantId, string $name, int $exceptId = 0): bool
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM ses_connections WHERE tenant_id = ? AND live_name = ? AND id <> ?', [$tenantId, $name, $exceptId]) > 0;
    }

    /**
     * Store what a check found, only while the connection is still at the version the check started
     * from: a person who changed the key or the region meanwhile wins, and the check's results are
     * dropped. These are derived columns, so they do not move the version a person edits against.
     *
     * @param array<string, mixed> $set
     */
    public function recordCheck(int $id, int $version, array $set): bool
    {
        return $this->db->update('ses_connections', $set, ['id' => $id, 'version' => $version]) === 1;
    }

    /** @param array{sandbox: bool, sending_enabled: bool, max_24h_send: ?int, sent_last_24h: ?int, max_send_rate: ?float} $account */
    public function addQuotaSample(SesConnection $connection, array $account): void
    {
        $this->db->insert('ses_quota_samples', [
            'tenant_id' => $connection->tenantId,
            'ses_connection_id' => $connection->id,
            'sampled_at' => $this->db->now(),
            'sandbox' => $account['sandbox'] ? 1 : 0,
            'sending_enabled' => $account['sending_enabled'] ? 1 : 0,
            'max_24h_send' => $account['max_24h_send'],
            'max_send_rate' => $account['max_send_rate'],
            'sent_last_24h' => $account['sent_last_24h'],
        ]);
    }

    public function countQuotaSamples(int $connectionId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM ses_quota_samples WHERE ses_connection_id = ?', [$connectionId]);
    }

    /** Messages that went through this connection; its erase detaches them. */
    public function countRawEvents(int $connectionId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM provider_raw_events WHERE ses_connection_id = ?', [$connectionId]);
    }

    public function countMessages(int $connectionId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE ses_connection_id = ?', [$connectionId]);
    }

    /**
     * Live connections with a key, of live tenants, not checked since $before: the oldest check first.
     *
     * @return list<int>
     */
    public function dueForCheck(string $before, int $limit): array
    {
        return array_map('intval', $this->db->column(
            'SELECT c.id FROM ses_connections c JOIN tenants t ON t.id = c.tenant_id LEFT JOIN tenants tp ON tp.id = t.parent_tenant_id'
            . ' WHERE c.deleted_at IS NULL AND t.deleted_at IS NULL AND tp.deleted_at IS NULL AND c.access_key_id IS NOT NULL'
            . ' AND (c.last_checked_at IS NULL OR c.last_checked_at < ?)'
            . ' ORDER BY c.last_checked_at IS NOT NULL, c.last_checked_at, c.id LIMIT ' . max(1, $limit),
            [$before],
        ));
    }
}
