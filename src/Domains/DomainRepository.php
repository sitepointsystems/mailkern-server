<?php

declare(strict_types=1);

namespace Mailkern\Domains;

use Mailkern\Db\ResourceRepository;

/** @extends ResourceRepository<Domain> */
final class DomainRepository extends ResourceRepository
{
    public const string PREFIX = 'dom';

    protected function table(): string
    {
        return 'sending_domains';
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
        return ['domain', 'mail_from_domain', 'connection_name', 'public_id'];
    }

    protected function source(): string
    {
        // connection_usable: the connection has a key AWS accepted at its last check.
        return '(SELECT d.*, c.public_id AS connection_public_id, c.name AS connection_name, c.region AS connection_region,'
            . ' c.deleted_at AS connection_deleted_at,'
            . ' (c.access_key_id IS NOT NULL AND c.secret_access_key_encrypted IS NOT NULL AND c.key_verified_at IS NOT NULL) AS connection_usable'
            . ' FROM sending_domains d JOIN ses_connections c ON c.id = d.ses_connection_id) AS src';
    }

    protected function hydrate(array $row): object
    {
        return Domain::fromRow($row);
    }

    public function byId(int $id): ?Domain
    {
        $row = $this->db->row("SELECT * FROM {$this->source()} WHERE id = ?", [$id]);
        return $row === null ? null : Domain::fromRow($row);
    }

    /**
     * The domain's messages, for its erase: those that may still go out (queued, preparing, sending) block it,
     * the rest are detached and keep their from address.
     *
     * @return array{in_flight: int, total: int}
     */
    public function messageCounts(int $domainId): array
    {
        return [
            'in_flight' => (int) $this->db->value("SELECT COUNT(*) FROM messages WHERE sending_domain_id = ? AND state IN ('queued','preparing','sending')", [$domainId]),
            'total' => (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE sending_domain_id = ?', [$domainId]),
        ];
    }

    /** The tenant's domain of this name: the live one, else the most recently deleted one, else null. */
    public function findByName(int $tenantId, string $domain): ?Domain
    {
        $row = $this->db->row("SELECT * FROM {$this->source()} WHERE tenant_id = ? AND domain = ? ORDER BY deleted_at IS NULL DESC, deleted_at DESC LIMIT 1", [$tenantId, strtolower($domain)]);
        return $row === null ? null : Domain::fromRow($row);
    }

    /** Whether a live domain of the tenant other than $exceptId has this name. */
    public function liveDomainTaken(int $tenantId, string $domain, int $exceptId = 0): bool
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM sending_domains WHERE tenant_id = ? AND live_domain = ? AND id <> ?', [$tenantId, $domain, $exceptId]) > 0;
    }

    /**
     * Store what a check found, only while the domain is still at the version the check started from (see
     * SesConnectionRepository::recordCheck): derived columns, so the version does not move.
     *
     * @param array<string, mixed> $set
     */
    public function recordCheck(int $id, int $version, array $set): bool
    {
        return $this->db->update('sending_domains', $set, ['id' => $id, 'version' => $version]) === 1;
    }

    /** Columns only the system writes (state, the identity's facts), without a version bump. @param array<string, mixed> $set */
    public function setDerived(int $id, array $set): void
    {
        $this->db->update('sending_domains', $set, ['id' => $id]);
    }

    /**
     * The domains of a connection, soft-deleted ones included, by name: what blocks erasing it.
     *
     * @return list<array{public_id: string, domain: string, deleted: bool}>
     */
    public function ofConnection(int $connectionId): array
    {
        return array_map(static fn (array $r): array => [
            'public_id' => (string) $r['public_id'],
            'domain' => (string) $r['domain'],
            'deleted' => $r['deleted_at'] !== null,
        ], $this->db->rows('SELECT public_id, domain, deleted_at FROM sending_domains WHERE ses_connection_id = ? ORDER BY domain, id', [$connectionId]));
    }

    /**
     * A connection's key or region changed: the identities it created belong to the old key's account or
     * the old region, so every domain on it starts again from "create the identity", pending until its next
     * check. Derived columns only.
     */
    public function resetIdentitiesOfConnection(int $connectionId): int
    {
        $ids = array_map('intval', $this->db->column('SELECT id FROM sending_domains WHERE ses_connection_id = ?', [$connectionId]));
        foreach ($ids as $id) {
            $this->resetIdentity($id);
            $this->db->update('sending_domains', [
                'state' => DomainState::PENDING,
                'state_reason' => 'The SES connection now uses another key or region. Mailkern creates the domain in SES there at the next check; publish the new DKIM records it shows then.',
            ], ['id' => $id]);
        }
        return count($ids);
    }

    /** Forget the SES identity of one domain and its records' lookups: the next check creates it again. */
    public function resetIdentity(int $id): void
    {
        $this->db->update('sending_domains', [
            'identity_created_at' => null, 'identity_region' => null, 'identity_status' => null, 'dkim_status' => null,
            'dkim_tokens' => null, 'mail_from_status' => null, 'mail_from_synced' => 0, 'identity_error' => null,
            'verified_at' => null, 'last_error' => null,
        ], ['id' => $id]);
        $this->db->execute('DELETE FROM dns_records WHERE sending_domain_id = ?', [$id]);
    }

    /**
     * Live domains of live tenants on live connections that are due for a check: verifying and pending
     * ones after $soonBefore, verified and failing ones after $lateBefore; never-checked ones first.
     *
     * @return list<int>
     */
    public function dueForCheck(string $soonBefore, string $lateBefore, int $limit): array
    {
        return array_map('intval', $this->db->column(
            'SELECT d.id FROM sending_domains d JOIN tenants t ON t.id = d.tenant_id LEFT JOIN tenants tp ON tp.id = t.parent_tenant_id JOIN ses_connections c ON c.id = d.ses_connection_id'
            . ' WHERE d.deleted_at IS NULL AND t.deleted_at IS NULL AND tp.deleted_at IS NULL AND c.deleted_at IS NULL'
            . " AND (d.last_checked_at IS NULL OR (d.state IN ('pending','verifying') AND d.last_checked_at < ?) OR d.last_checked_at < ?)"
            . ' ORDER BY d.last_checked_at IS NOT NULL, d.last_checked_at, d.id LIMIT ' . max(1, $limit),
            [$soonBefore, $lateBefore],
        ));
    }

    /**
     * The API keys whose domain list holds this domain, and how many domains each would keep without it.
     *
     * @return list<array{public_id: string, name: string, others: int}>
     */
    public function restrictedKeys(int $domainId): array
    {
        return array_map(static fn (array $r): array => [
            'public_id' => (string) $r['public_id'],
            'name' => (string) $r['name'],
            'others' => (int) $r['others'],
        ], $this->db->rows(
            'SELECT k.public_id, k.name, (SELECT COUNT(*) FROM api_key_domains o WHERE o.api_key_id = k.id AND o.sending_domain_id <> ?) AS others'
            . ' FROM api_key_domains akd JOIN api_keys k ON k.id = akd.api_key_id WHERE akd.sending_domain_id = ? ORDER BY k.name, k.id',
            [$domainId, $domainId],
        ));
    }

    /**
     * Public id => domain name, for the tenant's domains with these public ids (soft-deleted ones included).
     *
     * @param list<string> $publicIds
     * @return array<string, array{id: int, domain: string, deleted: bool}>
     */
    public function byPublicIds(int $tenantId, array $publicIds): array
    {
        if ($publicIds === []) {
            return [];
        }
        $rows = $this->db->rows(
            'SELECT id, public_id, domain, deleted_at FROM sending_domains WHERE tenant_id = ? AND public_id IN (' . implode(', ', array_fill(0, count($publicIds), '?')) . ')',
            array_merge([$tenantId], $publicIds),
        );
        $found = [];
        foreach ($rows as $r) {
            $found[(string) $r['public_id']] = ['id' => (int) $r['id'], 'domain' => (string) $r['domain'], 'deleted' => $r['deleted_at'] !== null];
        }
        return $found;
    }
}
