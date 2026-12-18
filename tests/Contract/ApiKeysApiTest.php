<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/** /v1/tenants/{tenant}/api-keys over HTTP, driven by a tenant's own API key. */
final class ApiKeysApiTest extends AppTestCase
{
    public function testAKeyManagesTheKeysOfItsTenantThroughTheWholeLifecycle(): void
    {
        $tenant = $this->tenant();
        $admin = $this->key($tenant, Scope::ALL, 'Admin key');
        $base = "/v1/tenants/{$tenant->publicId}/api-keys";

        $created = $this->http('POST', $base, $admin['secret'], ['name' => 'Worker', 'scopes' => [Scope::API_KEYS_READ], 'expires_at' => '2027-06-01T00:00:00Z']);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('api_keys.create', 201, $created->data());
        $secret = $created->data()['secret'];
        $id = $created->data()['api_key']['id'];
        self::assertSame('2027-06-01T00:00:00.000Z', $created->data()['api_key']['expires_at']);

        $me = $this->http('GET', '/v1/me', $secret);
        self::assertSame($id, $me->data()['api_key']['id'], 'The new secret works at once.');

        $got = $this->http('GET', "$base/$id", $admin['secret']);
        self::assertSame(200, $got->status);
        self::assertArrayNotHasKey('secret', $got->data());
        $this->assertMatchesResponseSchema('api_keys.get', 200, $got->data());

        $list = $this->http('GET', $base, $admin['secret'], query: ['q' => 'Work']);
        self::assertSame([$id], array_column($list->data()['data'], 'id'));
        $this->assertMatchesResponseSchema('api_keys.list', 200, $list->data());

        $updated = $this->http('PATCH', "$base/$id", $admin['secret'], ['name' => 'Worker 2', 'expires_at' => null], ['If-Match' => $got->headers['ETag']]);
        self::assertSame(200, $updated->status, $updated->body);
        self::assertSame(['Worker 2', null], [$updated->data()['name'], $updated->data()['expires_at']]);
        $this->assertMatchesResponseSchema('api_keys.update', 200, $updated->data());

        $deleted = $this->http('DELETE', "$base/$id", $admin['secret']);
        self::assertSame(200, $deleted->status);
        $this->assertMatchesResponseSchema('api_keys.delete', 200, $deleted->data());
        self::assertSame(401, $this->http('GET', '/v1/me', $secret)->status, 'A deleted key stops working at once.');

        $restored = $this->http('POST', "$base/$id/restore", $admin['secret']);
        self::assertSame(200, $restored->status);
        $this->assertMatchesResponseSchema('api_keys.restore', 200, $restored->data());
        self::assertSame(200, $this->http('GET', '/v1/me', $secret)->status);

        $this->http('DELETE', "$base/$id", $admin['secret']);
        $preview = $this->http('POST', "$base/$id/permanent-delete/preview", $admin['secret']);
        self::assertSame(200, $preview->status);
        $this->assertMatchesResponseSchema('api_keys.permanent_delete_preview', 200, $preview->data());
        $gone = $this->http('DELETE', "$base/$id/permanent", $admin['secret'], headers: ['Mailkern-Confirm' => $preview->data()['confirm_token']]);
        self::assertSame(204, $gone->status, $gone->body);
        $missing = $this->http('GET', "$base/$id", $admin['secret']);
        self::assertSame(404, $missing->status);
        $this->assertMatchesResponseSchema('api_keys.get', 404, $missing->data());
    }

    public function testRefusalsMatchTheContract(): void
    {
        $tenant = $this->tenant();
        $base = "/v1/tenants/{$tenant->publicId}/api-keys";
        $reader = $this->key($tenant, [Scope::API_KEYS_READ, Scope::API_KEYS_WRITE]);

        $escalation = $this->http('POST', $base, $reader['secret'], ['name' => 'Stronger', 'scopes' => [Scope::API_KEYS_DELETE]]);
        self::assertSame(422, $escalation->status);
        self::assertSame('scope_escalation', $escalation->data()['errors'][0]['code']);
        $this->assertMatchesResponseSchema('api_keys.create', 422, $escalation->data());

        $badSchema = $this->http('POST', $base, $reader['secret'], ['name' => 'x', 'scopes' => ['all']]);
        self::assertSame(422, $badSchema->status);
        self::assertContains('/scopes/0', array_column($badSchema->data()['errors'], 'pointer'), $badSchema->body);

        $noScope = $this->http('DELETE', "$base/{$reader['id']}", $reader['secret']);
        self::assertSame([403, 'missing_scope'], [$noScope->status, $noScope->data()['code']]);
        $this->assertMatchesResponseSchema('api_keys.delete', 403, $noScope->data());

        $noVersion = $this->http('PATCH', "$base/{$reader['id']}", $reader['secret'], ['name' => 'x']);
        self::assertSame(428, $noVersion->status);
        $this->assertMatchesResponseSchema('api_keys.update', 428, $noVersion->data());
        $badVersion = $this->http('PATCH', "$base/{$reader['id']}", $reader['secret'], ['name' => 'x'], ['If-Match' => 'yesterday']);
        self::assertSame(412, $badVersion->status);

        $this->services->tenantService()->delete($this->operatorActor(), $tenant->publicId);
        $op = $this->operatorSession();
        $parent = $this->httpAs($op, 'POST', $base, ['name' => 'Late']);
        self::assertSame([409, 'parent_deleted'], [$parent->status, $parent->data()['code']]);
        $this->assertMatchesResponseSchema('api_keys.create', 409, $parent->data());
    }

    public function testOperatorsManageAnyTenantsKeysWithTheirSession(): void
    {
        $tenant = $this->tenant();
        $op = $this->operatorSession();
        $created = $this->httpAs($op, 'POST', "/v1/tenants/{$tenant->publicId}/api-keys", ['name' => 'By an operator', 'scopes' => Scope::ALL]);
        self::assertSame(201, $created->status, $created->body);
        self::assertSame(Scope::ALL, $created->data()['api_key']['scopes']);
        self::assertStringStartsWith('session-op', $created->data()['api_key']['created_by']);
    }
}
