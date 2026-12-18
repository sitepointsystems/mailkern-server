<?php

declare(strict_types=1);

namespace Mailkern\Tests\Isolation;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Usage\UsageRecorder;

/**
 * Parent tenants (docs/PLAN.md slice 12): a parent reaches its own children and no other tenant; a child never
 * sees its parent or its siblings. Over HTTP, over MCP and in the admin UI, for keys and for people.
 */
final class ParentTenantTest extends AppTestCase
{
    public function testAParentReachesItsChildrenAndNoOtherTenant(): void
    {
        $parent = $this->tenant('Parent Co');
        $other = $this->tenant('Other Co');
        $otherChild = $this->services->tenantService()->createChild($this->operatorActor(), $other->publicId, ['name' => 'Other child']);
        $key = $this->key($parent, Scope::ALL, 'Parent key');

        // The parent's key creates a child, with a limit of its own.
        $created = $this->http('POST', "/v1/tenants/{$parent->publicId}/children", $key['secret'], ['name' => 'Customer One', 'limits' => ['daily_messages' => 500]]);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('child_tenants.create', 201, $created->body);
        $child = $created->data();
        self::assertSame([$parent->publicId, 'Customer One', 500], [$child['parent_tenant_id'], $child['name'], $child['limits']['daily_messages']]);
        $childId = (string) $child['id'];

        // ... and manages what the child holds: its keys, its members, its suppressions, its webhooks.
        $childKey = $this->http('POST', "/v1/tenants/$childId/api-keys", $key['secret'], ['name' => 'Customer One server', 'scopes' => [Scope::MESSAGES_WRITE]]);
        self::assertSame(201, $childKey->status, $childKey->body);
        self::assertSame($childId, $childKey->data()['api_key']['tenant_id']);
        self::assertSame(201, $this->http('POST', "/v1/tenants/$childId/members", $key['secret'], ['email' => 'customer.one@example.com', 'name' => 'Customer One', 'role' => 'owner'])->status);
        self::assertSame(201, $this->http('POST', "/v1/tenants/$childId/suppressions", $key['secret'], ['email' => 'never@example.com'])->status);
        self::assertSame(200, $this->http('GET', "/v1/tenants/$childId/ses-connections", $key['secret'])->status);
        self::assertSame(200, $this->http('GET', "/v1/tenants/$childId/domains", $key['secret'])->status);
        self::assertSame(200, $this->http('GET', "/v1/tenants/$childId/webhooks", $key['secret'])->status);

        // Its limits and usage are the parent's to read and to set; suspending it stops its sending.
        $this->services->usageRecorder()->increment((int) $this->db->value('SELECT id FROM tenants WHERE public_id = ?', [$childId]), UsageRecorder::ACCEPTED, 37);
        $usage = $this->http('GET', '/v1/usage', $key['secret'], query: ['tenant' => $childId]);
        self::assertSame(200, $usage->status, $usage->body);
        self::assertSame([$childId, 37, 500], [$usage->data()['tenant_id'], $usage->data()['totals'][UsageRecorder::ACCEPTED], $usage->data()['today']['daily_messages_limit']]);
        $own = $this->http('GET', '/v1/usage', $key['secret'])->data();
        self::assertSame([$parent->publicId, 0, 37], [$own['tenant_id'], $own['today']['messages_accepted'], $own['today']['messages_counted']], 'The parent\'s limit counts its children too.');
        $suspended = $this->http('PATCH', "/v1/tenants/{$parent->publicId}/children/$childId", $key['secret'], ['status' => 'suspended', 'limits' => ['daily_messages' => 100]], ['If-Match' => '"v1"']);
        self::assertSame(200, $suspended->status, $suspended->body);
        self::assertSame(['suspended', false, 'tenant_suspended', 100], [$suspended->data()['status'], $suspended->data()['sending']['allowed'], $suspended->data()['sending']['reason'], $suspended->data()['limits']['daily_messages']]);
        $trail = $this->http('GET', '/v1/audit-events', $key['secret'], query: ['tenant' => $childId, 'limit' => '100']);
        self::assertSame([$childId], array_values(array_unique(array_column($trail->data()['data'], 'tenant_id'))));
        self::assertContains('tenant.updated', array_column($trail->data()['data'], 'action'));
        self::assertContains('child_tenant.updated', array_column($this->http('GET', '/v1/audit-events', $key['secret'], query: ['limit' => '100'])->data()['data'], 'action'));

        // The list holds its own children and nobody else's.
        $list = $this->http('GET', "/v1/tenants/{$parent->publicId}/children", $key['secret'], query: ['state' => 'all']);
        self::assertSame([$childId], array_column($list->data()['data'], 'id'));

        // Another tenant and another tenant's child do not exist for it: by their own path, or named as its child.
        foreach ([
            ['GET', "/v1/tenants/{$other->publicId}/api-keys"],
            ['GET', "/v1/tenants/{$other->publicId}/children"],
            ['GET', "/v1/tenants/{$other->publicId}/children/{$otherChild->publicId}"],
            ['GET', "/v1/tenants/{$parent->publicId}/children/{$otherChild->publicId}"],
            ['DELETE', "/v1/tenants/{$parent->publicId}/children/{$otherChild->publicId}"],
            ['GET', "/v1/tenants/{$otherChild->publicId}/api-keys"],
            ['GET', "/v1/tenants/{$otherChild->publicId}/messages"],
            ['POST', "/v1/tenants/{$otherChild->publicId}/suppressions"],
        ] as [$method, $path]) {
            $response = $this->http($method, $path, $key['secret'], $method === 'POST' ? ['email' => 'sneaky@example.com'] : null);
            self::assertSame(404, $response->status, "$method $path: " . $response->body);
        }
        self::assertSame(404, $this->http('GET', '/v1/usage', $key['secret'], query: ['tenant' => $otherChild->publicId])->status);
        self::assertSame([$parent->publicId], array_values(array_unique(array_column($this->http('GET', '/v1/audit-events', $key['secret'], query: ['tenant' => $otherChild->publicId, 'limit' => '100'])->data()['data'], 'tenant_id'))), 'Another tenant\'s child named: its own trail, as before.');
        self::assertSame('Other child', $this->services->tenantService()->get($this->operatorActor(), $otherChild->publicId)->name, 'Untouched.');

        // Its scopes still apply in the child: a read-only key reads children and cannot create or change them.
        $reader = $this->key($parent, [Scope::TENANTS_READ, Scope::API_KEYS_READ], 'Parent reader');
        self::assertSame(200, $this->http('GET', "/v1/tenants/{$parent->publicId}/children/$childId", $reader['secret'])->status);
        self::assertSame(200, $this->http('GET', "/v1/tenants/$childId/api-keys", $reader['secret'])->status);
        self::assertSame(403, $this->http('POST', "/v1/tenants/{$parent->publicId}/children", $reader['secret'], ['name' => 'Nope'])->status);
        self::assertSame(403, $this->http('POST', "/v1/tenants/$childId/api-keys", $reader['secret'], ['name' => 'Nope'])->status);

        // MCP: the same answers.
        $actor = $this->services->apiKeyAuthenticator()->authenticate($key['secret'], '10.0.0.2');
        $children = $this->tool($actor, 'child_tenants_list', ['tenant' => $parent->publicId]);
        self::assertSame([$childId], array_column($children['structuredContent']['data'], 'id'));
        self::assertSame(200, $this->tool($actor, 'api_keys_list', ['tenant' => $childId])['structuredContent']['status'] ?? 200);
        self::assertSame(404, $this->tool($actor, 'child_tenants_get', ['tenant' => $parent->publicId, 'child' => $otherChild->publicId])['structuredContent']['status']);
        self::assertSame(404, $this->tool($actor, 'api_keys_list', ['tenant' => $otherChild->publicId])['structuredContent']['status']);

        // The parent's members reach the child with their role in the parent; never another tenant's child.
        $owner = $this->member($parent, 'owner', 'owner@parent.example');
        $session = $this->signIn($owner);
        self::assertSame(200, $this->httpAs($session, 'GET', "/v1/tenants/$childId/api-keys")->status);
        self::assertSame(404, $this->httpAs($session, 'GET', "/v1/tenants/{$otherChild->publicId}/api-keys")->status);
        $viewer = $this->signIn($this->member($parent, 'viewer', 'viewer@parent.example'));
        self::assertSame(200, $this->httpAs($viewer, 'GET', "/v1/tenants/{$parent->publicId}/children")->status);
        self::assertSame(403, $this->httpAs($viewer, 'POST', "/v1/tenants/{$parent->publicId}/children", ['name' => 'Nope'])->status);

        // The admin UI: the parent's Child tenants tab lists its child; the child's pages show the parent in the breadcrumb.
        $page = $this->browser($session, 'GET', "/tenants/{$parent->publicId}/children");
        self::assertSame(200, $page->status);
        self::assertStringContainsString('Customer One', $page->body);
        self::assertStringNotContainsString('Other child', $page->body);
        $tabs = $this->dom($page)->query('//*[@data-tenant-tabs]//a[@aria-current="page"]');
        self::assertSame('Child tenants', trim((string) $tabs->item(0)?->textContent));
        $childPage = $this->browser($session, 'GET', "/tenants/$childId/api-keys");
        self::assertSame(200, $childPage->status);
        self::assertStringContainsString('Parent Co', (string) $this->dom($childPage)->query('//*[@data-breadcrumb]')->item(0)?->textContent);
        self::assertStringContainsString('Customer One server', $childPage->body);
        self::assertSame(404, $this->browser($session, 'GET', "/tenants/{$otherChild->publicId}/api-keys")->status);
        self::assertSame(404, $this->browser($session, 'GET', "/tenants/{$parent->publicId}/children/{$otherChild->publicId}/edit")->status);
    }

    public function testAChildNeverSeesItsParentOrSiblings(): void
    {
        $parent = $this->tenant('Parent Co');
        $operator = $this->operatorActor();
        $child = $this->services->tenantService()->createChild($operator, $parent->publicId, ['name' => 'Customer One']);
        $sibling = $this->services->tenantService()->createChild($operator, $parent->publicId, ['name' => 'Customer Two']);
        $parentKey = $this->key($parent, Scope::ALL, 'Parent secret key name');
        // The parent acts in the child: the child's trail does not name the parent's key.
        self::assertSame(201, $this->http('POST', "/v1/tenants/{$child->publicId}/api-keys", $parentKey['secret'], ['name' => 'Made by the parent'])->status);
        $parentPerson = $this->signIn($this->member($parent, 'owner', 'owner@parent-co.example'));
        self::assertSame(201, $this->httpAs($parentPerson, 'POST', "/v1/tenants/{$child->publicId}/suppressions", ['email' => 'never@example.com'])->status);
        $key = $this->key($child, Scope::ALL, 'Child key');
        // Who made its records is not named either: not the parent's key, not the parent's people.
        foreach (["/v1/tenants/{$child->publicId}/api-keys", "/v1/tenants/{$child->publicId}/suppressions", '/v1/me'] as $path) {
            $records = $this->http('GET', $path, $key['secret']);
            self::assertSame(200, $records->status, $path);
            self::assertStringNotContainsString('Parent secret key name', $records->body, $path);
            self::assertStringNotContainsString('parent-co.example', $records->body, $path);
        }

        // What it is told about itself: no parent.
        $me = $this->http('GET', '/v1/me', $key['secret']);
        self::assertSame(200, $me->status);
        self::assertNull($me->data()['tenant']['parent_tenant_id']);
        foreach ([$parent->publicId, $sibling->publicId, 'Parent Co', 'Customer Two'] as $hidden) {
            self::assertStringNotContainsString($hidden, $me->body);
        }

        // Its parent, its sibling and their children's routes do not exist for it.
        foreach ([
            ['GET', "/v1/tenants/{$parent->publicId}/api-keys"],
            ['GET', "/v1/tenants/{$parent->publicId}/children"],
            ['GET', "/v1/tenants/{$parent->publicId}/children/{$sibling->publicId}"],
            ['GET', "/v1/tenants/{$parent->publicId}/children/{$child->publicId}"],
            ['PATCH', "/v1/tenants/{$parent->publicId}/children/{$child->publicId}"],
            ['GET', "/v1/tenants/{$sibling->publicId}/api-keys"],
            ['GET', "/v1/tenants/{$sibling->publicId}/members"],
            ['GET', "/v1/tenants/{$child->publicId}/children/{$sibling->publicId}"],
        ] as [$method, $path]) {
            $response = $this->http($method, $path, $key['secret'], $method === 'PATCH' ? ['status' => 'active'] : null, ['If-Match' => '"v1"']);
            self::assertSame(404, $response->status, "$method $path: " . $response->body);
        }
        self::assertSame(404, $this->http('GET', '/v1/usage', $key['secret'], query: ['tenant' => $parent->publicId])->status);
        self::assertSame(404, $this->http('GET', '/v1/usage', $key['secret'], query: ['tenant' => $sibling->publicId])->status);

        // It has no children and cannot make any: one level only, said without naming a parent.
        self::assertSame([], $this->http('GET', "/v1/tenants/{$child->publicId}/children", $key['secret'])->data()['data']);
        $refused = $this->http('POST', "/v1/tenants/{$child->publicId}/children", $key['secret'], ['name' => 'Grandchild']);
        self::assertSame([403, 'cannot_have_children'], [$refused->status, $refused->data()['code']]);
        self::assertStringNotContainsString('parent', strtolower((string) $refused->data()['detail']));

        // Its audit trail and usage: its own, nothing of the parent.
        $trail = $this->http('GET', '/v1/audit-events', $key['secret'], query: ['tenant' => $parent->publicId, 'limit' => '100']);
        self::assertSame([$child->publicId], array_values(array_unique(array_column($trail->data()['data'], 'tenant_id'))));
        self::assertStringNotContainsString('Parent secret key name', $trail->body);
        foreach ([$parent->publicId, $sibling->publicId, 'Customer Two'] as $hidden) {
            self::assertStringNotContainsString($hidden, $trail->body);
        }
        $parentEvent = (string) $this->db->value('SELECT public_id FROM audit_events WHERE tenant_id = ? LIMIT 1', [$parent->id]);
        self::assertSame(404, $this->http('GET', "/v1/audit-events/$parentEvent", $key['secret'])->status);
        $usage = $this->http('GET', '/v1/usage', $key['secret']);
        self::assertSame($child->publicId, $usage->data()['tenant_id']);
        self::assertStringNotContainsString($parent->publicId, $usage->body);

        // MCP: the same.
        self::assertNull($this->tool($key['actor'], 'me_get', [])['structuredContent']['tenant']['parent_tenant_id']);
        self::assertSame([], $this->tool($key['actor'], 'child_tenants_list', ['tenant' => $child->publicId])['structuredContent']['data']);
        self::assertSame(404, $this->tool($key['actor'], 'child_tenants_list', ['tenant' => $parent->publicId])['structuredContent']['status']);
        self::assertSame(404, $this->tool($key['actor'], 'api_keys_list', ['tenant' => $sibling->publicId])['structuredContent']['status']);

        // Its own people: their tenant and nothing above or beside it, in the API and the admin UI.
        $session = $this->signIn($this->member($child, 'owner', 'owner@customer-one.example'));
        self::assertSame(404, $this->httpAs($session, 'GET', "/v1/tenants/{$parent->publicId}/api-keys")->status);
        self::assertSame(404, $this->httpAs($session, 'GET', "/v1/tenants/{$sibling->publicId}/api-keys")->status);
        $page = $this->browser($session, 'GET', "/tenants/{$child->publicId}/api-keys");
        self::assertSame(200, $page->status);
        foreach ([$parent->publicId, $sibling->publicId, 'Parent Co', 'Customer Two', 'Child tenants'] as $hidden) {
            self::assertStringNotContainsString($hidden, $page->body, "The child's page shows $hidden.");
        }
        $audit = $this->browser($session, 'GET', "/tenants/{$child->publicId}/audit");
        self::assertSame(200, $audit->status);
        self::assertStringNotContainsString('Parent secret key name', $audit->body);
        self::assertStringNotContainsString('Parent Co', $audit->body);
        self::assertSame(404, $this->browser($session, 'GET', "/tenants/{$parent->publicId}/api-keys")->status);
        self::assertSame(404, $this->browser($session, 'GET', "/tenants/{$parent->publicId}/children")->status);
        self::assertSame(404, $this->browser($session, 'GET', "/tenants/{$sibling->publicId}/api-keys")->status);
    }

    /**
     * @param array<string, mixed> $arguments
     * @return array<string, mixed>
     */
    private function tool(Actor $actor, string $name, array $arguments): array
    {
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $arguments]], $actor);
        return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
    }
}
