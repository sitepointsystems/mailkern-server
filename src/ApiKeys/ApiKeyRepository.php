<?php

declare(strict_types=1);

namespace Mailkern\ApiKeys;

use Mailkern\Db\ResourceRepository;

/** @extends ResourceRepository<ApiKey> */
final class ApiKeyRepository extends ResourceRepository
{
    public const string PREFIX = 'key';

    protected function table(): string
    {
        return 'api_keys';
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
        return ['name', 'prefix', 'public_id'];
    }

    protected function source(): string
    {
        // domain_public_ids: the domain restriction's list (api_key_domains), soft-deleted domains included.
        return '(SELECT k.*, (SELECT GROUP_CONCAT(d.public_id ORDER BY d.public_id SEPARATOR \',\') FROM api_key_domains akd'
            . ' JOIN sending_domains d ON d.id = akd.sending_domain_id WHERE akd.api_key_id = k.id) AS domain_public_ids FROM api_keys k) AS src';
    }

    protected function hydrate(array $row): object
    {
        return ApiKey::fromRow($row);
    }

    /**
     * Restrict a key to these domains (ids of the key's tenant), or lift the restriction with null.
     * Derived from the key's own update, which moves its version.
     *
     * @param list<int>|null $domainIds
     */
    public function setDomains(int $keyId, int $tenantId, ?array $domainIds): void
    {
        $this->db->execute('DELETE FROM api_key_domains WHERE api_key_id = ?', [$keyId]);
        $this->db->update('api_keys', ['domain_restricted' => $domainIds === null ? 0 : 1], ['id' => $keyId]);
        foreach ($domainIds ?? [] as $domainId) {
            $this->db->insert('api_key_domains', ['tenant_id' => $tenantId, 'api_key_id' => $keyId, 'sending_domain_id' => $domainId]);
        }
    }

    /**
     * The key for a secret's hash, with the state of its tenant, for authentication.
     *
     * @return array{key: ApiKey, tenant_public_id: string, tenant_deleted: bool, tenant_status: string, tenant_is_child: bool}|null
     */
    public function bySecretHash(string $hash): ?array
    {
        return $this->forAuthentication('k.secret_hash', $hash);
    }

    /**
     * The key with this public id, with the state of its tenant: for the mail server's outbound call (M2.8), which
     * names the key that logged in to submit and must find it still live.
     *
     * @return array{key: ApiKey, tenant_public_id: string, tenant_deleted: bool, tenant_status: string, tenant_is_child: bool}|null
     */
    public function byPublicIdForAuthentication(string $publicId): ?array
    {
        return $this->forAuthentication('k.public_id', $publicId);
    }

    /** @return array{key: ApiKey, tenant_public_id: string, tenant_deleted: bool, tenant_status: string, tenant_is_child: bool}|null */
    private function forAuthentication(string $column, string $value): ?array
    {
        $row = $this->db->row(
            'SELECT k.*, t.public_id AS t_public_id, t.deleted_at AS t_deleted_at, t.status AS t_status, t.parent_tenant_id AS t_parent_id, tp.deleted_at AS tp_deleted_at'
            . ' FROM api_keys k JOIN tenants t ON t.id = k.tenant_id LEFT JOIN tenants tp ON tp.id = t.parent_tenant_id WHERE ' . $column . ' = ?',
            [$value],
        );
        if ($row === null) {
            return null;
        }
        // A child of a deleted parent is deleted by inheritance (docs/PLAN.md section 5): its keys stop working too.
        return [
            'key' => ApiKey::fromRow($row),
            'tenant_public_id' => (string) $row['t_public_id'],
            'tenant_deleted' => $row['t_deleted_at'] !== null || $row['tp_deleted_at'] !== null,
            'tenant_status' => (string) $row['t_status'],
            'tenant_is_child' => $row['t_parent_id'] !== null,
        ];
    }

    /** Record use at most once a minute, so authentication does not write on every request. */
    public function touch(int $id): void
    {
        $now = $this->db->now();
        $this->db->execute('UPDATE api_keys SET last_used_at = ? WHERE id = ? AND (last_used_at IS NULL OR last_used_at < ? - INTERVAL 1 MINUTE)', [$now, $id, $now]);
    }
}
