<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Db\ListQuery;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/** API keys: the secret, authentication, scopes, tenant isolation and the delete rules. */
final class ApiKeyServiceTest extends AppTestCase
{
    public function testTheSecretIsShownOnceAndOnlyItsHmacIsStored(): void
    {
        $tenant = $this->tenant();
        $created = $this->services->apiKeyService()->create(Actor::system(), $tenant->publicId, ['name' => 'Server']);
        self::assertMatchesRegularExpression('/^mk_[0-9a-f]{48}$/', $created['secret']);
        self::assertSame(substr($created['secret'], 0, 11), $created['key']->prefix);
        self::assertSame(Scope::DEFAULT, $created['key']->scopes);
        $row = $this->db->row('SELECT * FROM api_keys WHERE id = ?', [$created['key']->id]);
        self::assertSame($this->services->apiKeyService()->hashSecret($created['secret']), $row['secret_hash']);
        self::assertStringNotContainsString(substr($created['secret'], 11), (string) json_encode($row));
        self::assertStringNotContainsString(substr($created['secret'], 11), (string) $this->db->value('SELECT GROUP_CONCAT(detail) FROM audit_events'));
        self::assertArrayNotHasKey('secret', $created['key']->toApi($tenant->publicId));
    }

    public function testAuthenticationRefusesUnknownMalformedDeletedAndExpiredKeysAlike(): void
    {
        $tenant = $this->tenant();
        $auth = $this->services->apiKeyAuthenticator();
        $good = $this->key($tenant);
        self::assertSame($good['id'], $auth->authenticate($good['secret'], '10.1.1.1')->publicId);
        self::assertNotNull($this->db->value('SELECT last_used_at FROM api_keys WHERE public_id = ?', [$good['id']]));

        $this->assertRefused(fn () => $auth->authenticate('mk_' . str_repeat('0', 48), null), 401, 'unauthenticated');
        $this->assertRefused(fn () => $auth->authenticate('not a key', null), 401, 'unauthenticated');

        $expiring = $this->services->apiKeyService()->create(Actor::system(), $tenant->publicId, ['name' => 'Short', 'expires_at' => '2026-12-03T13:00:00Z']);
        self::assertSame($expiring['key']->publicId, $auth->authenticate($expiring['secret'], null)->publicId);
        $this->clock->advance('PT1H');
        $this->assertRefused(fn () => $auth->authenticate($expiring['secret'], null), 401, 'unauthenticated');

        $this->services->apiKeyService()->delete(Actor::system(), $tenant->publicId, $good['id']);
        $this->assertRefused(fn () => $auth->authenticate($good['secret'], null), 401, 'unauthenticated');
        $this->services->apiKeyService()->restore(Actor::system(), $tenant->publicId, $good['id']);
        self::assertSame($good['id'], $auth->authenticate($good['secret'], null)->publicId);
    }

    public function testAKeyReachesOnlyItsOwnTenant(): void
    {
        $mine = $this->tenant('Mine');
        $theirs = $this->tenant('Theirs');
        $me = $this->key($mine)['actor'];
        $theirKey = $this->key($theirs);
        $service = $this->services->apiKeyService();

        self::assertCount(1, $service->list($me, $mine->publicId, new ListQuery())->items);
        $this->assertRefused(fn () => $service->list($me, $theirs->publicId, new ListQuery()), 404, 'not_found');
        $this->assertRefused(fn () => $service->get($me, $theirs->publicId, $theirKey['id']), 404, 'not_found');
        $this->assertRefused(fn () => $service->get($me, $mine->publicId, $theirKey['id']), 404, 'not_found');
        $this->assertRefused(fn () => $service->create($me, $theirs->publicId, ['name' => 'Sneaky']), 404, 'not_found');
        $this->assertRefused(fn () => $service->delete($me, $mine->publicId, $theirKey['id']), 404, 'not_found');
        $this->assertRefused(fn () => $service->update($me, $theirs->publicId, $theirKey['id'], 1, ['name' => 'x']), 404, 'not_found');
        self::assertNull($this->db->value('SELECT deleted_at FROM api_keys WHERE public_id = ?', [$theirKey['id']]));
    }

    public function testEachOperationNeedsItsScope(): void
    {
        $tenant = $this->tenant();
        $target = $this->key($tenant, name: 'Target')['id'];
        $service = $this->services->apiKeyService();
        $readOnly = $this->key($tenant, [Scope::AUDIT_READ])['actor'];
        $reader = $this->key($tenant, [Scope::API_KEYS_READ])['actor'];
        $writer = $this->key($tenant, [Scope::API_KEYS_READ, Scope::API_KEYS_WRITE])['actor'];

        $this->assertRefused(fn () => $service->list($readOnly, $tenant->publicId, new ListQuery()), 403, 'missing_scope');
        $this->assertRefused(fn () => $service->create($reader, $tenant->publicId, ['name' => 'x']), 403, 'missing_scope');
        $this->assertRefused(fn () => $service->delete($writer, $tenant->publicId, $target), 403, 'missing_scope');
        $this->assertRefused(fn () => $service->restore($writer, $tenant->publicId, $target), 403, 'missing_scope');
        $this->assertRefused(fn () => $service->previewHardDelete($writer, $tenant->publicId, $target), 403, 'missing_scope');
        $updated = $service->update($writer, $tenant->publicId, $target, 1, ['name' => 'Renamed']);
        self::assertSame('Renamed', $updated->name);
    }

    public function testAKeyCannotCreateOrMakeAStrongerKey(): void
    {
        $tenant = $this->tenant();
        $writer = $this->key($tenant, [Scope::API_KEYS_READ, Scope::API_KEYS_WRITE]);
        $service = $this->services->apiKeyService();
        $refusal = $this->assertRefused(fn () => $service->create($writer['actor'], $tenant->publicId, ['name' => 'Stronger', 'scopes' => Scope::ALL]), 422, 'validation_failed');
        self::assertSame('scope_escalation', $refusal->extra['errors'][0]['code']);
        $this->assertRefused(fn () => $service->update($writer['actor'], $tenant->publicId, $writer['id'], 1, ['scopes' => Scope::ALL]), 422, 'validation_failed');
        self::assertSame([Scope::API_KEYS_READ], $service->create($writer['actor'], $tenant->publicId, ['name' => 'Default'])['key']->scopes);
    }

    public function testKeysOfADeletedTenantCanBeNeitherCreatedNorRestored(): void
    {
        $tenant = $this->tenant();
        $key = $this->key($tenant);
        $service = $this->services->apiKeyService();
        $service->delete(Actor::system(), $tenant->publicId, $key['id']);
        $this->services->tenantService()->delete(Actor::system(), $tenant->publicId);
        $this->assertRefused(fn () => $service->create(Actor::system(), $tenant->publicId, ['name' => 'x']), 409, 'parent_deleted');
        $this->assertRefused(fn () => $service->restore(Actor::system(), $tenant->publicId, $key['id']), 409, 'parent_deleted');
    }

    public function testSoftDeleteIsIdempotentAndEditingADeletedKeyIsRefused(): void
    {
        $tenant = $this->tenant();
        $key = $this->key($tenant);
        $service = $this->services->apiKeyService();
        $first = $service->delete(Actor::system(), $tenant->publicId, $key['id']);
        $second = $service->delete(Actor::system(), $tenant->publicId, $key['id']);
        self::assertSame([$first->deletedAt, $first->version], [$second->deletedAt, $second->version]);
        $this->assertRefused(fn () => $service->update(Actor::system(), $tenant->publicId, $key['id'], $first->version, ['name' => 'x']), 409, 'deleted');
        $this->assertRefused(fn () => $service->restore(Actor::system(), $tenant->publicId, $this->key($tenant)['id']), 409, 'not_deleted');
    }

    public function testPermanentDeleteDetachesTheKeyFromWhatItDid(): void
    {
        $tenant = $this->tenant();
        $doer = $this->key($tenant);
        $service = $this->services->apiKeyService();
        $child = $service->create($doer['actor'], $tenant->publicId, ['name' => 'Made by a key'])['key'];
        $service->delete(Actor::system(), $tenant->publicId, $doer['id']);

        $preview = $service->previewHardDelete(Actor::system(), $tenant->publicId, $doer['id']);
        $detach = array_column($preview['will_detach'], 'count', 'type');
        self::assertSame(['audit_event' => 1, 'record' => 1], $detach);
        $service->hardDelete(Actor::system(), $tenant->publicId, $doer['id'], $preview['confirm_token']);

        self::assertNull($this->db->value('SELECT id FROM api_keys WHERE public_id = ?', [$doer['id']]));
        $row = $this->db->row('SELECT created_by_type, created_by_id, created_by_label FROM api_keys WHERE id = ?', [$child->id]);
        self::assertSame(['api_key', null], [$row['created_by_type'], $row['created_by_id']]);
        self::assertStringStartsWith('Server key (mk_', (string) $row['created_by_label']);
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE actor_type = 'api_key' AND actor_id IS NOT NULL AND actor_label LIKE 'Server key%'"));
        $this->assertRefused(fn () => $service->hardDelete(Actor::system(), $tenant->publicId, $doer['id'], $preview['confirm_token']), 404, 'not_found');
    }

    public function testAConfirmTokenWorksOnceAndExpires(): void
    {
        $tenant = $this->tenant();
        $service = $this->services->apiKeyService();
        $a = $this->key($tenant, name: 'A')['id'];
        $b = $this->key($tenant, name: 'B')['id'];
        $service->delete(Actor::system(), $tenant->publicId, $a);
        $service->delete(Actor::system(), $tenant->publicId, $b);

        $tokenA = $service->previewHardDelete(Actor::system(), $tenant->publicId, $a)['confirm_token'];
        $this->assertRefused(fn () => $service->hardDelete(Actor::system(), $tenant->publicId, $b, $tokenA), 409, 'confirmation_invalid');
        $this->assertRefused(fn () => $service->hardDelete(Actor::system(), $tenant->publicId, $a, $tokenA . 'x'), 409, 'confirmation_invalid');
        $this->assertRefused(fn () => $service->hardDelete(Actor::system(), $tenant->publicId, $a, 'garbage'), 409, 'confirmation_invalid');

        $tokenB = $service->previewHardDelete(Actor::system(), $tenant->publicId, $b)['confirm_token'];
        $this->clock->advance('PT601S');
        $this->assertRefused(fn () => $service->hardDelete(Actor::system(), $tenant->publicId, $b, $tokenB), 409, 'confirmation_expired');

        $fresh = $service->previewHardDelete(Actor::system(), $tenant->publicId, $b)['confirm_token'];
        $this->services->redis()->set('mk:confirm:used:' . hash('sha256', $fresh), '1');
        $this->assertRefused(fn () => $service->hardDelete(Actor::system(), $tenant->publicId, $b, $fresh), 409, 'confirmation_used');
    }
}
