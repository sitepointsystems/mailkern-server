<?php

declare(strict_types=1);

namespace Mailkern\ApiKeys;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Db\ListQuery;
use Mailkern\Db\Page;
use Mailkern\Deletion\ActorReferences;
use Mailkern\Deletion\ConfirmTokens;
use Mailkern\Deletion\DeletionPlan;
use Mailkern\Deletion\NotDeleted;
use Mailkern\Domains\DomainRepository;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Secrets;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * API keys of a tenant, managed by operators and by the tenant's own keys (within their scopes).
 * Delete rules (docs/PLAN.md section 5): a soft-deleted key stops authenticating at once and works
 * again after restore unless it expired; hard delete detaches it from audit events and from records it
 * created or deleted. The secret exists in plain text only in the response that creates the key.
 */
final class ApiKeyService
{
    public function __construct(
        private readonly Connection $db,
        private readonly ApiKeyRepository $keys,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
        private readonly ConfirmTokens $tokens,
        private readonly ActorReferences $references,
        private readonly Secrets $secrets,
        private readonly Clock $clock,
        private readonly DomainRepository $domains,
    ) {
    }

    public function hashSecret(string $secret): string
    {
        return $this->secrets->mac('api-key', $secret);
    }

    /**
     * @param array<string, mixed> $input
     * @return array{key: ApiKey, secret: string, tenant: Tenant}
     */
    public function create(Actor $actor, string $tenantPublicId, array $input): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::API_KEYS_WRITE);
        $clean = ApiKeyRules::forCreate($input, $actor, $this->clock->now(), $tenant->id);
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore it before adding keys.');
        }
        $secret = 'mk_' . bin2hex(random_bytes(24));
        $key = $this->db->transaction(function () use ($actor, $tenant, $clean, $secret): ApiKey {
            $domainIds = $this->domainIds($tenant, $clean['domains']);
            $key = $this->keys->create([
                'name' => $clean['name'],
                'prefix' => substr($secret, 0, 11),
                'secret_hash' => $this->hashSecret($secret),
                'scopes' => json_encode($clean['scopes'], JSON_THROW_ON_ERROR),
                'expires_at' => $clean['expires_at'],
            ], $actor, $tenant->id);
            if ($domainIds !== null) {
                $this->keys->setDomains($key->id, $tenant->id, $domainIds);
                $key = $this->keys->find($key->publicId, $tenant->id) ?? throw Failure::notFound('API key');
            }
            $this->audit->record($actor, $tenant->id, 'api_key.created', 'api_key', $key->publicId, ['name' => $key->name, 'scopes' => $key->scopes, 'domains' => $clean['domains']]);
            return $key;
        });
        return ['key' => $key, 'secret' => $secret, 'tenant' => $tenant];
    }

    public function get(Actor $actor, string $tenantPublicId, string $publicId): ApiKey
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::API_KEYS_READ);
        return $this->keys->find($publicId, $tenant->id) ?? throw Failure::notFound('API key');
    }

    /** @return Page<ApiKey> */
    public function list(Actor $actor, string $tenantPublicId, ListQuery $query): Page
    {
        return $this->keys->list($query, $this->tenant($actor, $tenantPublicId, Scope::API_KEYS_READ)->id);
    }

    /** @param array<string, mixed> $input */
    public function update(Actor $actor, string $tenantPublicId, string $publicId, ?int $version, array $input): ApiKey
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::API_KEYS_WRITE);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag) so a concurrent change is not overwritten.');
        }
        $clean = ApiKeyRules::forUpdate($input, $actor, $this->clock->now(), $tenant->id);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId, $version, $clean): ApiKey {
            $key = $this->keys->find($publicId, $tenant->id) ?? throw Failure::notFound('API key');
            if ($key->isDeleted()) {
                throw Failure::conflict('deleted', 'This API key is deleted. Restore it before editing it.');
            }
            if ($key->version !== $version) {
                throw Failure::preconditionFailed("The API key changed since version $version; it is at version {$key->version}. Load it again.");
            }
            $columns = $clean;
            unset($columns['domains']);
            if (array_key_exists('scopes', $columns)) {
                $columns['scopes'] = json_encode($columns['scopes'], JSON_THROW_ON_ERROR);
            }
            $newDomains = array_key_exists('domains', $clean);
            $domainIds = $newDomains ? $this->domainIds($tenant, $clean['domains']) : null;
            if ($newDomains) {
                $columns['domain_restricted'] = $domainIds === null ? 0 : 1;
            }
            $this->keys->update($key->id, $version, $columns) || throw Failure::preconditionFailed('The API key changed while you saved. Load it again.');
            if ($newDomains) {
                $this->keys->setDomains($key->id, $tenant->id, $domainIds);
            }
            $detail = ['fields' => array_keys($clean)];
            if ($newDomains) {
                $detail['domains'] = $clean['domains'];
            }
            $this->audit->record($actor, $tenant->id, 'api_key.updated', 'api_key', $key->publicId, $detail);
            return $this->keys->find($publicId, $tenant->id) ?? throw Failure::notFound('API key');
        });
    }

    public function delete(Actor $actor, string $tenantPublicId, string $publicId): ApiKey
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::API_KEYS_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): ApiKey {
            $key = $this->keys->find($publicId, $tenant->id) ?? throw Failure::notFound('API key');
            if ($key->isDeleted()) {
                return $key;
            }
            $this->keys->softDelete($key->id, $actor);
            $this->audit->record($actor, $tenant->id, 'api_key.deleted', 'api_key', $key->publicId);
            return $this->keys->find($publicId, $tenant->id) ?? throw Failure::notFound('API key');
        });
    }

    public function restore(Actor $actor, string $tenantPublicId, string $publicId): ApiKey
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::API_KEYS_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): ApiKey {
            $key = $this->keys->find($publicId, $tenant->id) ?? throw Failure::notFound('API key');
            if (!$key->isDeleted()) {
                throw Failure::conflict('not_deleted', 'This API key is not deleted.');
            }
            if ($tenant->isInactive()) {
                throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore the tenant first.');
            }
            $this->keys->restore($key->id);
            $this->audit->record($actor, $tenant->id, 'api_key.restored', 'api_key', $key->publicId);
            return $this->keys->find($publicId, $tenant->id) ?? throw Failure::notFound('API key');
        });
    }

    /** @return array<string, mixed> */
    public function previewHardDelete(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::API_KEYS_DELETE);
        $key = $this->keys->find($publicId, $tenant->id) ?? throw Failure::notFound('API key');
        NotDeleted::refuse($key->isDeleted(), 'API key');
        $plan = $this->plan($key);
        return $plan->toApi() + $this->tokens->issue($actor, $plan);
    }

    public function hardDelete(Actor $actor, string $tenantPublicId, string $publicId, ?string $token): void
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::API_KEYS_DELETE);
        $this->db->transaction(function () use ($actor, $tenant, $publicId, $token): void {
            $found = $this->keys->find($publicId, $tenant->id) ?? throw Failure::notFound('API key');
            $key = $this->keys->lock($found->id) ?? throw Failure::notFound('API key');
            NotDeleted::refuse($key->isDeleted(), 'API key');
            $plan = $this->plan($key);
            $this->tokens->consume($token, $actor, $plan);
            $this->references->detach(Actor::API_KEY, $key->id);
            $this->keys->hardDelete($key->id);
            $this->audit->record($actor, $tenant->id, 'api_key.erased', 'api_key', $key->publicId, ['name' => $key->name] + $plan->toApi());
        });
    }

    public function plan(ApiKey $key): DeletionPlan
    {
        $plan = new DeletionPlan('api_key', $key->publicId, $key->name);
        $this->references->addTo($plan, Actor::API_KEY, $key->id);
        return $plan;
    }

    /**
     * The row ids of a domain restriction's public ids: each must be a live sending domain of the tenant.
     *
     * @param list<string>|null $publicIds
     * @return list<int>|null
     */
    private function domainIds(Tenant $tenant, ?array $publicIds): ?array
    {
        if ($publicIds === null) {
            return null;
        }
        $found = $this->domains->byPublicIds($tenant->id, $publicIds);
        $ids = [];
        foreach ($publicIds as $i => $publicId) {
            $domain = $found[$publicId] ?? throw Failure::field("/domains/$i", 'not_found', "This tenant has no sending domain $publicId.");
            if ($domain['deleted']) {
                throw Failure::field("/domains/$i", 'deleted', "The sending domain {$domain['domain']} is deleted. Restore it first, or leave it out.");
            }
            $ids[] = $domain['id'];
        }
        return $ids;
    }

    /** The tenant in the path, if the actor reaches it (404 otherwise), and the scope there (403). */
    public function tenant(Actor $actor, string $tenantPublicId, string $scope): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        return $tenant;
    }
}
