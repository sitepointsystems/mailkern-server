<?php

declare(strict_types=1);

namespace Mailkern\Auth;

use Mailkern\ApiKeys\ApiKeyRepository;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\Kernel\Secrets;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\TenantRepository;

/**
 * Turns "Authorization: Bearer mk_…" into an actor. Refused alike (401, one message, so a caller learns
 * nothing about which keys exist): unknown keys, soft-deleted keys, expired keys and keys of a
 * soft-deleted tenant or of a child whose parent is soft-deleted. A parent tenant's key (slice 12) comes
 * with the parent's live children, which it reaches with its own scopes.
 */
final class ApiKeyAuthenticator
{
    public function __construct(
        private readonly ApiKeyRepository $keys,
        private readonly Secrets $secrets,
        private readonly Clock $clock,
        private readonly TenantRepository $tenants,
    ) {
    }

    public function authenticate(string $secret, ?string $ip): Actor
    {
        $refused = Failure::unauthenticated('The API key is not valid. It may be wrong, deleted or expired.');
        if (preg_match('/^mk_[0-9a-f]{48}$/', $secret) !== 1) {
            throw $refused;
        }
        return $this->live($this->keys->bySecretHash($this->secrets->mac('api-key', $secret)), $ip) ?? throw $refused;
    }

    /**
     * The key that logged in to the mail server's submission port, by its public id (M2.8): the outbound call names
     * it, and it must still be live, as authenticate() would find it now. Null when it is not.
     */
    public function submitter(string $publicId): ?Actor
    {
        if (!Ids::valid($publicId, ApiKeyRepository::PREFIX)) {
            return null;
        }
        return $this->live($this->keys->byPublicIdForAuthentication($publicId), null);
    }

    /** @param array{key: \Mailkern\ApiKeys\ApiKey, tenant_public_id: string, tenant_deleted: bool, tenant_status: string, tenant_is_child: bool}|null $found */
    private function live(?array $found, ?string $ip): ?Actor
    {
        if ($found === null) {
            return null;
        }
        $key = $found['key'];
        if ($key->isDeleted() || $key->isExpired($this->clock->now()) || $found['tenant_deleted']) {
            return null;
        }
        $this->keys->touch($key->id);
        $children = $found['tenant_is_child'] ? [] : $this->tenants->liveChildIds($key->tenantId);
        return Actor::apiKey($key->id, $key->publicId, $key->name . ' (' . $key->prefix . '…)', $key->tenantId, $found['tenant_public_id'], $key->scopes, $ip, $children, $key->name);
    }
}
