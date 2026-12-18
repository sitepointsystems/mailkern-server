<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Retention settings over HTTP and MCP (slice 13): they travel on the tenant as `retention` (the tenant's own
 * settings, null where not set) and `retention_effective` (the days that apply); operators set them through
 * tenants.create and tenants.update, a parent through child_tenants.create and child_tenants.update. Every
 * answer matches the OpenAPI document.
 */
final class RetentionApiTest extends AppTestCase
{
    public function testOperatorsSetATenantsRetentionAndEveryAnswerMatchesTheSchema(): void
    {
        $op = $this->operatorSession();
        $plain = $this->httpAs($op, 'POST', '/v1/tenants', ['name' => 'mailkern-default']);
        self::assertSame(201, $plain->status, $plain->body);
        $this->assertMatchesResponseSchema('tenants.create', 201, $plain->body);
        self::assertSame(['message_bodies_days' => null, 'ledger_days' => null, 'audit_days' => null, 'usage_days' => null, 'trace_days' => null, 'quarantine_days' => null, 'mail_trash_days' => null, 'mail_junk_days' => null, 'mail_days' => null], $plain->data()['retention']);
        self::assertSame(['message_bodies_days' => 3, 'ledger_days' => 30, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $plain->data()['retention_effective'], 'decision 10\'s defaults');

        $created = $this->httpAs($op, 'POST', '/v1/tenants', ['name' => 'mailkern-kept', 'retention' => ['message_bodies_days' => 7, 'ledger_days' => 90]]);
        self::assertSame(201, $created->status, $created->body);
        self::assertSame(['message_bodies_days' => 7, 'ledger_days' => 90, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $created->data()['retention_effective']);
        $id = $created->data()['id'];

        $changed = $this->httpAs($op, 'PATCH', "/v1/tenants/$id", ['retention' => ['ledger_days' => 365]], ['If-Match' => '"v1"']);
        self::assertSame(200, $changed->status, $changed->body);
        $this->assertMatchesResponseSchema('tenants.update', 200, $changed->body);
        self::assertSame(['message_bodies_days' => null, 'ledger_days' => 365, 'audit_days' => null, 'usage_days' => null, 'trace_days' => null, 'quarantine_days' => null, 'mail_trash_days' => null, 'mail_junk_days' => null, 'mail_days' => null], $changed->data()['retention'], 'replaced as a whole');
        self::assertSame(['message_bodies_days' => 3, 'ledger_days' => 365, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $changed->data()['retention_effective']);
        $this->assertMatchesResponseSchema('tenants.get', 200, $this->httpAs($op, 'GET', "/v1/tenants/$id")->body);
        $this->assertMatchesResponseSchema('tenants.list', 200, $this->httpAs($op, 'GET', '/v1/tenants')->body);

        $tooLong = $this->httpAs($op, 'PATCH', "/v1/tenants/$id", ['retention' => ['ledger_days' => 3651]], ['If-Match' => '"v2"']);
        self::assertSame(422, $tooLong->status);
        self::assertSame('/retention/ledger_days', $tooLong->data()['errors'][0]['pointer']);
        $this->assertMatchesResponseSchema('tenants.update', 422, $tooLong->data());

        $bodiesLonger = $this->httpAs($op, 'PATCH', "/v1/tenants/$id", ['retention' => ['message_bodies_days' => 60, 'ledger_days' => 30]], ['If-Match' => '"v2"']);
        self::assertSame(422, $bodiesLonger->status);
        self::assertSame([['pointer' => '/retention/message_bodies_days', 'code' => 'range']], array_map(static fn (array $e): array => ['pointer' => $e['pointer'], 'code' => $e['code']], $bodiesLonger->data()['errors']));

        $unknown = $this->httpAs($op, 'PATCH', "/v1/tenants/$id", ['retention' => ['forever' => true]], ['If-Match' => '"v2"']);
        self::assertSame(422, $unknown->status);

        $cleared = $this->httpAs($op, 'PATCH', "/v1/tenants/$id", ['retention' => ['message_bodies_days' => null, 'ledger_days' => null]], ['If-Match' => '"v2"']);
        self::assertSame(200, $cleared->status, $cleared->body);
        self::assertSame(['message_bodies_days' => 3, 'ledger_days' => 30, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $cleared->data()['retention_effective']);

        // The change is in the tenant's trail with the old and new settings.
        $audit = $this->db->value("SELECT detail FROM audit_events WHERE action = 'tenant.updated' ORDER BY id DESC LIMIT 1");
        self::assertStringContainsString('retention', (string) $audit);
    }

    public function testAParentSetsItsChildrensRetentionAndAChildSeesWhatApplies(): void
    {
        $parent = $this->tenant('Parent Co');
        $secret = $this->key($parent, [Scope::TENANTS_READ, Scope::TENANTS_WRITE], 'Parent key')['secret'];
        $base = "/v1/tenants/{$parent->publicId}/children";

        $created = $this->http('POST', $base, $secret, ['name' => 'mailkern-child', 'retention' => ['message_bodies_days' => 1, 'ledger_days' => 7]]);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('child_tenants.create', 201, $created->body);
        self::assertSame(['message_bodies_days' => 1, 'ledger_days' => 7, 'audit_days' => null, 'usage_days' => null, 'trace_days' => null, 'quarantine_days' => null, 'mail_trash_days' => null, 'mail_junk_days' => null, 'mail_days' => null], $created->data()['retention']);
        $child = $created->data()['id'];

        $updated = $this->http('PATCH', "$base/$child", $secret, ['retention' => ['message_bodies_days' => null, 'ledger_days' => null]], ['If-Match' => '"v1"']);
        self::assertSame(200, $updated->status, $updated->body);
        $this->assertMatchesResponseSchema('child_tenants.update', 200, $updated->body);
        self::assertSame(['message_bodies_days' => 3, 'ledger_days' => 30, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $updated->data()['retention_effective'], 'the parent sets nothing: the defaults');

        $refused = $this->http('PATCH', "$base/$child", $secret, ['retention' => ['message_bodies_days' => 0]], ['If-Match' => '"v2"']);
        self::assertSame(422, $refused->status);
        $this->assertMatchesResponseSchema('child_tenants.update', 422, $refused->data());

        // When an operator gives the parent a setting, a child without its own keeps it, and sees only the numbers.
        $op = $this->operatorSession();
        self::assertSame(200, $this->httpAs($op, 'PATCH', "/v1/tenants/{$parent->publicId}", ['retention' => ['message_bodies_days' => 2, 'ledger_days' => 14]], ['If-Match' => '"v1"'])->status);
        self::assertSame(['message_bodies_days' => 2, 'ledger_days' => 14, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $this->http('GET', "$base/$child", $secret)->data()['retention_effective']);
        $childTenant = $this->services->tenantService()->get(Actor::system(), $child);
        $me = $this->http('GET', '/v1/me', $this->key($childTenant)['secret']);
        $this->assertMatchesResponseSchema('me.get', 200, $me->body);
        self::assertSame(['message_bodies_days' => null, 'ledger_days' => null, 'audit_days' => null, 'usage_days' => null, 'trace_days' => null, 'quarantine_days' => null, 'mail_trash_days' => null, 'mail_junk_days' => null, 'mail_days' => null], $me->data()['tenant']['retention']);
        self::assertSame(['message_bodies_days' => 2, 'ledger_days' => 14, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $me->data()['tenant']['retention_effective']);
    }

    public function testTheMcpToolsTakeRetention(): void
    {
        $parent = $this->tenant('Parent Co');
        $actor = $this->key($parent, Scope::ALL, 'Parent key')['actor'];
        $rpc = fn (string $method, array $params = []): array => json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => $method, 'params' => $params], $actor), JSON_THROW_ON_ERROR), true)['result'];

        $tools = array_column($rpc('tools/list')['tools'], null, 'name');
        foreach (['child_tenants_create', 'child_tenants_update'] as $tool) {
            $retention = $tools[$tool]['inputSchema']['properties']['retention'] ?? self::fail("$tool takes no retention");
            self::assertSame(['message_bodies_days', 'ledger_days', 'audit_days', 'usage_days', 'trace_days', 'quarantine_days', 'mail_trash_days', 'mail_junk_days', 'mail_days'], array_keys($retention['properties']), $tool);
            self::assertSame(365, $retention['properties']['message_bodies_days']['maximum']);
            self::assertSame(3650, $retention['properties']['ledger_days']['maximum']);
        }

        $created = $rpc('tools/call', ['name' => 'child_tenants_create', 'arguments' => ['tenant' => $parent->publicId, 'name' => 'mailkern-mcp-child', 'retention' => ['ledger_days' => 90]]]);
        self::assertFalse($created['isError'] ?? false, json_encode($created));
        self::assertSame(['message_bodies_days' => 3, 'ledger_days' => 90, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $created['structuredContent']['retention_effective']);
        $updated = $rpc('tools/call', ['name' => 'child_tenants_update', 'arguments' => ['tenant' => $parent->publicId, 'child' => $created['structuredContent']['id'], 'version' => 1, 'retention' => ['message_bodies_days' => 400]]]);
        self::assertTrue($updated['isError']);
        self::assertSame(422, $updated['structuredContent']['status']);
    }

    public function testAnOperatorSetsRetentionWithTheTenantTools(): void
    {
        $tenant = $this->tenant('mailkern-mcp');
        $operator = $this->operatorActor();
        $rpc = fn (string $method, array $params = []): array => json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => $method, 'params' => $params], $operator), JSON_THROW_ON_ERROR), true)['result'];

        $tools = array_column($rpc('tools/list')['tools'], null, 'name');
        foreach (['tenants_create', 'tenants_update'] as $tool) {
            self::assertSame(['message_bodies_days', 'ledger_days', 'audit_days', 'usage_days', 'trace_days', 'quarantine_days', 'mail_trash_days', 'mail_junk_days', 'mail_days'], array_keys($tools[$tool]['inputSchema']['properties']['retention']['properties'] ?? []), $tool);
        }
        $updated = $rpc('tools/call', ['name' => 'tenants_update', 'arguments' => ['tenant' => $tenant->publicId, 'version' => 1, 'retention' => ['message_bodies_days' => 10, 'ledger_days' => 100]]]);
        self::assertFalse($updated['isError'] ?? false, json_encode($updated));
        $this->assertMatchesResponseSchema('tenants.update', 200, $updated['structuredContent']);
        self::assertSame(['message_bodies_days' => 10, 'ledger_days' => 100, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $updated['structuredContent']['retention_effective']);

        // A tenant's own key cannot keep its mail longer through the tool.
        $key = $this->key($tenant, Scope::ALL)['actor'];
        $refused = json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'tenants_update', 'arguments' => ['tenant' => $tenant->publicId, 'version' => 2, 'retention' => ['ledger_days' => 3650]]]], $key), JSON_THROW_ON_ERROR), true)['result'];
        self::assertTrue($refused['isError']);
        self::assertSame(403, $refused['structuredContent']['status']);
        self::assertSame(100, $this->services->tenantService()->get(Actor::system(), $tenant->publicId)->effectiveRetention()['ledger_days']);
    }
}
