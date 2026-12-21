<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Usage\UsageRecorder;

/**
 * GET /v1/usage and the tenant's limits over HTTP and MCP (slice 10): every answer matches the OpenAPI
 * document, refusals are problems with the field, and usage has no operation that writes.
 */
final class UsageApiTest extends AppTestCase
{
    public function testTheReportMatchesItsSchemaForAKeyAMemberAndAnOperator(): void
    {
        $tenant = $this->tenant('Acme');
        $this->services->usageRecorder()->increment($tenant->id, UsageRecorder::ACCEPTED, 3);
        $key = $this->key($tenant, [Scope::USAGE_READ]);

        $mine = $this->http('GET', '/v1/usage', $key['secret'], query: ['from' => '2026-12-01', 'metric' => UsageRecorder::ACCEPTED]);
        self::assertSame(200, $mine->status, $mine->body);
        $this->assertMatchesResponseSchema('usage.list', 200, $mine->body);
        self::assertSame(['object' => 'usage', 'tenant_id' => $tenant->publicId, 'from' => '2026-12-01', 'to' => '2026-12-03'], array_intersect_key($mine->data(), array_flip(['object', 'tenant_id', 'from', 'to'])));
        self::assertSame([UsageRecorder::ACCEPTED => 3], $mine->data()['totals']);
        self::assertSame([['tenant_id' => $tenant->publicId, 'day' => '2026-12-03', 'metric' => UsageRecorder::ACCEPTED, 'count' => 3]], $mine->data()['data']);

        $member = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));
        $asMember = $this->httpAs($member, 'GET', '/v1/usage', query: ['tenant' => $tenant->publicId]);
        self::assertSame(200, $asMember->status, $asMember->body);
        $this->assertMatchesResponseSchema('usage.list', 200, $asMember->body);

        $all = $this->httpAs($this->operatorSession(), 'GET', '/v1/usage');
        self::assertSame(200, $all->status);
        $this->assertMatchesResponseSchema('usage.list', 200, $all->body);
        self::assertNull($all->data()['today']);
    }

    public function testRefusalsAreProblemsWithTheField(): void
    {
        $tenant = $this->tenant('Acme');
        $other = $this->tenant('Other');
        $key = $this->key($tenant);

        $anonymous = $this->http('GET', '/v1/usage');
        self::assertSame(401, $anonymous->status);
        $this->assertMatchesResponseSchema('usage.list', 401, $anonymous->data());

        $narrow = $this->http('GET', '/v1/usage', $this->key($tenant, [Scope::MESSAGES_READ], 'Narrow')['secret']);
        self::assertSame([403, 'missing_scope'], [$narrow->status, $narrow->data()['code']]);
        $this->assertMatchesResponseSchema('usage.list', 403, $narrow->data());

        $foreign = $this->http('GET', '/v1/usage', $key['secret'], query: ['tenant' => $other->publicId]);
        self::assertSame(404, $foreign->status);
        $this->assertMatchesResponseSchema('usage.list', 404, $foreign->data());

        $member = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $unnamed = $this->httpAs($member, 'GET', '/v1/usage');
        self::assertSame(422, $unnamed->status);
        self::assertSame(['/tenant', 'required'], [$unnamed->data()['errors'][0]['pointer'], $unnamed->data()['errors'][0]['code']]);
        $this->assertMatchesResponseSchema('usage.list', 422, $unnamed->data());

        $bad = $this->http('GET', '/v1/usage', $key['secret'], query: ['to' => '2026-13-01']);
        self::assertSame(422, $bad->status);
        self::assertSame('/to', $bad->data()['errors'][0]['pointer']);

        // Usage is read-only: no method but GET.
        foreach (['POST', 'PATCH', 'DELETE'] as $method) {
            self::assertSame(405, $this->http($method, '/v1/usage', $key['secret'])->status, $method);
        }
    }

    public function testTheTenantsLimitsTravelOnTheTenantAndOnlyOperatorsSetThem(): void
    {
        $op = $this->operatorSession();
        $created = $this->httpAs($op, 'POST', '/v1/tenants', ['name' => 'Limited', 'limits' => ['daily_messages' => 100]]);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('tenants.create', 201, $created->body);
        self::assertSame(['daily_messages' => 100, 'quarantine_bytes' => null, 'mail_storage_bytes' => null, 'mail_storage_messages' => null], $created->data()['limits']);
        $id = $created->data()['id'];

        $raised = $this->httpAs($op, 'PATCH', "/v1/tenants/$id", ['limits' => ['daily_messages' => 250]], ['If-Match' => '"v1"']);
        self::assertSame(200, $raised->status, $raised->body);
        $this->assertMatchesResponseSchema('tenants.update', 200, $raised->body);
        self::assertSame(['daily_messages' => 250, 'quarantine_bytes' => null, 'mail_storage_bytes' => null, 'mail_storage_messages' => null], $raised->data()['limits']);

        $refused = $this->httpAs($op, 'PATCH', "/v1/tenants/$id", ['limits' => ['daily_messages' => 0]], ['If-Match' => '"v2"']);
        self::assertSame(422, $refused->status);
        self::assertSame('/limits/daily_messages', $refused->data()['errors'][0]['pointer']);
        $this->assertMatchesResponseSchema('tenants.update', 422, $refused->data());

        $cleared = $this->httpAs($op, 'PATCH', "/v1/tenants/$id", ['limits' => ['daily_messages' => null]], ['If-Match' => '"v2"']);
        self::assertSame(['daily_messages' => null, 'quarantine_bytes' => null, 'mail_storage_bytes' => null, 'mail_storage_messages' => null], $cleared->data()['limits']);
        $this->assertMatchesResponseSchema('tenants.get', 200, $this->httpAs($op, 'GET', "/v1/tenants/$id")->body);

        // A tenant's own key reads its limit on GET /v1/me and in the usage report, and cannot change it.
        $tenant = $this->services->tenantService()->get(Actor::system(), $id);
        $key = $this->key($tenant);
        self::assertSame(403, $this->http('PATCH', "/v1/tenants/$id", $key['secret'], ['limits' => ['daily_messages' => 1_000_000]], ['If-Match' => '"v3"'])->status);
        self::assertNull($this->http('GET', '/v1/usage', $key['secret'])->data()['today']['daily_messages_limit']);
    }

    public function testTheMcpToolListsTheReportAndNoToolWritesUsage(): void
    {
        $tenant = $this->tenant('Acme');
        $this->services->usageRecorder()->increment($tenant->id, UsageRecorder::API_REQUESTS, 2);
        $key = $this->key($tenant);
        $rpc = fn (Actor $actor, string $method, array $params = []): array => json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => $method, 'params' => $params], $actor), JSON_THROW_ON_ERROR), true);

        $tools = array_column($rpc($key['actor'], 'tools/list')['result']['tools'], null, 'name');
        self::assertSame(['usage_list'], array_values(array_filter(array_keys($tools), static fn (string $n): bool => str_starts_with($n, 'usage'))));
        $schema = $tools['usage_list']['inputSchema'];
        self::assertSame(['tenant', 'from', 'to', 'metric', 'limit', 'cursor'], array_keys($schema['properties']));
        self::assertSame(UsageRecorder::METRICS, $schema['properties']['metric']['enum']);
        self::assertSame([], $schema['required'] ?? []);

        $result = $rpc($key['actor'], 'tools/call', ['name' => 'usage_list', 'arguments' => ['metric' => UsageRecorder::API_REQUESTS, 'limit' => 5]])['result'];
        self::assertFalse($result['isError'], json_encode($result));
        $this->assertMatchesResponseSchema('usage.list', 200, $result['structuredContent']);
        self::assertSame([UsageRecorder::API_REQUESTS => 3], $result['structuredContent']['totals'], 'the two before and this call; listing the tools is not one');

        $refused = $rpc($key['actor'], 'tools/call', ['name' => 'usage_list', 'arguments' => ['metric' => 'opens']])['result'];
        self::assertTrue($refused['isError']);
        self::assertSame(422, $refused['structuredContent']['status']);
    }
}
