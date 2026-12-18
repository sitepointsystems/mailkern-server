<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/**
 * /v1/tenants/{tenant}/children over HTTP with a parent tenant's API key (slice 12): every status the contract
 * names, each body checked against its schema, and the same operations over MCP.
 */
final class ChildTenantsApiTest extends AppTestCase
{
    public function testTheWholeLifecycleOverHttpWithAParentsKey(): void
    {
        $parent = $this->tenant('Parent Co');
        $secret = $this->key($parent, Scope::ALL, 'Parent key')['secret'];
        $base = "/v1/tenants/{$parent->publicId}/children";

        $invalid = $this->http('POST', $base, $secret, ['name' => '']);
        self::assertSame(422, $invalid->status);
        $this->assertMatchesResponseSchema('child_tenants.create', 422, $invalid->data());

        $created = $this->http('POST', $base, $secret, ['name' => 'Customer One', 'limits' => ['daily_messages' => 100]]);
        self::assertSame(201, $created->status, $created->body);
        self::assertSame('"v1"', $created->headers['ETag']);
        $this->assertMatchesResponseSchema('child_tenants.create', 201, $created->data());
        self::assertSame($parent->publicId, $created->data()['parent_tenant_id']);
        $id = $created->data()['id'];
        $path = "$base/$id";

        $got = $this->http('GET', $path, $secret);
        self::assertSame(200, $got->status);
        $this->assertMatchesResponseSchema('child_tenants.get', 200, $got->data());
        $list = $this->http('GET', $base, $secret, query: ['limit' => '10']);
        self::assertSame([$id], array_column($list->data()['data'], 'id'));
        $this->assertMatchesResponseSchema('child_tenants.list', 200, $list->data());
        self::assertSame([$id], array_column($this->http('GET', $base, $secret, query: ['q' => 'Customer'])->data()['data'], 'id'));

        $noVersion = $this->http('PATCH', $path, $secret, ['name' => 'Customer One Ltd']);
        self::assertSame([428, 'version_required'], [$noVersion->status, $noVersion->data()['code']]);
        $this->assertMatchesResponseSchema('child_tenants.update', 428, $noVersion->data());
        $stale = $this->http('PATCH', $path, $secret, ['name' => 'Customer One Ltd'], ['If-Match' => '"v9"']);
        self::assertSame([412, 'version_mismatch'], [$stale->status, $stale->data()['code']]);
        $this->assertMatchesResponseSchema('child_tenants.update', 412, $stale->data());
        $updated = $this->http('PATCH', $path, $secret, ['name' => 'Customer One Ltd', 'status' => 'suspended'], ['If-Match' => '"v1"']);
        self::assertSame(200, $updated->status, $updated->body);
        self::assertSame(['Customer One Ltd', 'suspended', '"v2"'], [$updated->data()['name'], $updated->data()['status'], $updated->headers['ETag']]);
        $this->assertMatchesResponseSchema('child_tenants.update', 200, $updated->data());

        $early = $this->http('POST', "$path/permanent-delete/preview", $secret);
        self::assertSame([409, 'not_deleted'], [$early->status, $early->data()['code']]);
        $this->assertMatchesResponseSchema('child_tenants.permanent_delete_preview', 409, $early->data());

        $deleted = $this->http('DELETE', $path, $secret);
        self::assertSame(200, $deleted->status);
        self::assertNotNull($deleted->data()['deleted_at']);
        $this->assertMatchesResponseSchema('child_tenants.delete', 200, $deleted->data());
        self::assertSame([], $this->http('GET', $base, $secret)->data()['data']);
        self::assertSame([$id], array_column($this->http('GET', $base, $secret, query: ['state' => 'deleted'])->data()['data'], 'id'));

        $restored = $this->http('POST', "$path/restore", $secret);
        self::assertSame(200, $restored->status);
        $this->assertMatchesResponseSchema('child_tenants.restore', 200, $restored->data());
        $again = $this->http('POST', "$path/restore", $secret);
        self::assertSame([409, 'not_deleted'], [$again->status, $again->data()['code']]);
        $this->assertMatchesResponseSchema('child_tenants.restore', 409, $again->data());

        $this->http('DELETE', $path, $secret);
        $preview = $this->http('POST', "$path/permanent-delete/preview", $secret);
        self::assertSame(200, $preview->status);
        $this->assertMatchesResponseSchema('child_tenants.permanent_delete_preview', 200, $preview->data());
        $unconfirmed = $this->http('DELETE', "$path/permanent", $secret);
        self::assertSame([428, 'confirmation_required'], [$unconfirmed->status, $unconfirmed->data()['code']]);
        $this->assertMatchesResponseSchema('child_tenants.delete_permanently', 428, $unconfirmed->data());
        $erased = $this->http('DELETE', "$path/permanent", $secret, null, ['Mailkern-Confirm' => (string) $preview->data()['confirm_token']]);
        self::assertSame(204, $erased->status, $erased->body);
        self::assertSame(404, $this->http('GET', $path, $secret)->status);
        $this->assertMatchesResponseSchema('child_tenants.get', 404, $this->http('GET', $path, $secret)->data());
    }

    public function testRefusalsCarryTheirCodes(): void
    {
        $parent = $this->tenant('Parent Co');
        $child = $this->services->tenantService()->createChild($this->operatorActor(), $parent->publicId, ['name' => 'Customer One']);
        $childKey = $this->key($child, Scope::ALL, 'Child key');
        $grandchild = $this->http('POST', "/v1/tenants/{$child->publicId}/children", $childKey['secret'], ['name' => 'Grandchild']);
        self::assertSame([403, 'cannot_have_children'], [$grandchild->status, $grandchild->data()['code']]);
        $this->assertMatchesResponseSchema('child_tenants.create', 403, $grandchild->data());

        $narrow = $this->key($parent, [Scope::TENANTS_READ], 'Reader');
        $refused = $this->http('POST', "/v1/tenants/{$parent->publicId}/children", $narrow['secret'], ['name' => 'Nope']);
        self::assertSame([403, 'missing_scope'], [$refused->status, $refused->data()['code']]);

        $op = $this->operatorSession();
        self::assertSame(200, $this->httpAs($op, 'DELETE', "/v1/tenants/{$parent->publicId}")->status);
        $underDeleted = $this->httpAs($op, 'POST', "/v1/tenants/{$parent->publicId}/children", ['name' => 'Late']);
        self::assertSame([409, 'deleted'], [$underDeleted->status, $underDeleted->data()['code'] ?? null], $underDeleted->body);
        $this->assertMatchesResponseSchema('child_tenants.create', 409, $underDeleted->data());
        $blocked = $this->httpAs($op, 'POST', "/v1/tenants/{$parent->publicId}/permanent-delete/preview");
        self::assertSame(200, $blocked->status);
        self::assertNull($blocked->data()['confirm_token'], 'A parent with children cannot be erased.');
        $childRestore = $this->httpAs($op, 'POST', "/v1/tenants/{$child->publicId}/restore");
        self::assertSame([409, 'not_deleted'], [$childRestore->status, $childRestore->data()['code']]);
        $operatorView = $this->httpAs($op, 'GET', "/v1/tenants/{$child->publicId}");
        self::assertSame($parent->publicId, $operatorView->data()['parent_tenant_id'], 'Operators see the parent.');
        self::assertSame([false, 'tenant_deleted'], [$operatorView->data()['sending']['allowed'], $operatorView->data()['sending']['reason']]);
    }

    public function testTheChildTenantToolsOverMcp(): void
    {
        $parent = $this->tenant('Parent Co');
        $actor = $this->key($parent, Scope::ALL, 'Parent key')['actor'];
        $call = function (string $name, array $arguments) use ($actor): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $arguments]], $actor);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        };
        $names = array_column(json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/list'], $actor), JSON_THROW_ON_ERROR), true)['result']['tools'], 'name');
        foreach (['child_tenants_list', 'child_tenants_create', 'child_tenants_get', 'child_tenants_update', 'child_tenants_delete', 'child_tenants_restore', 'child_tenants_delete_permanently'] as $tool) {
            self::assertContains($tool, $names);
        }

        $created = $call('child_tenants_create', ['tenant' => $parent->publicId, 'name' => 'Customer One']);
        self::assertFalse($created['isError'] ?? false, json_encode($created));
        $id = $created['structuredContent']['id'];
        $actor = $this->services->apiKeyAuthenticator()->authenticate($this->key($parent, Scope::ALL, 'Second')['secret'], '10.0.0.2');
        self::assertSame([$id], array_column($call('child_tenants_list', ['tenant' => $parent->publicId])['structuredContent']['data'], 'id'));
        $updated = $call('child_tenants_update', ['tenant' => $parent->publicId, 'child' => $id, 'version' => 1, 'limits' => ['daily_messages' => 50]]);
        self::assertSame(50, $updated['structuredContent']['limits']['daily_messages'], json_encode($updated));
        self::assertNotNull($call('child_tenants_delete', ['tenant' => $parent->publicId, 'child' => $id])['structuredContent']['deleted_at']);
        // Without a confirm token the permanent delete tool answers with the preview and its token.
        $preview = $call('child_tenants_delete_permanently', ['tenant' => $parent->publicId, 'child' => $id]);
        $token = $preview['structuredContent']['confirm_token'] ?? null;
        self::assertIsString($token, json_encode($preview));
        $call('child_tenants_delete_permanently', ['tenant' => $parent->publicId, 'child' => $id, 'confirm_token' => $token]);
        self::assertSame(404, $call('child_tenants_get', ['tenant' => $parent->publicId, 'child' => $id])['structuredContent']['status']);
    }
}
