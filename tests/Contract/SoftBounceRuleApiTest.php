<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The soft bounce rule over HTTP and MCP (#291): `soft_bounces` (the tenant's own settings) and
 * `soft_bounces_effective` on every tenant; set by operators through tenants.*, by a parent through
 * child_tenants.*; the new suppression reason soft_bounced in the suppressions API. Every answer matches the
 * OpenAPI document.
 */
final class SoftBounceRuleApiTest extends AppTestCase
{
    public function testOperatorsSetTheRuleAndEveryAnswerMatchesTheSchema(): void
    {
        $op = $this->operatorSession();
        $created = $this->httpAs($op, 'POST', '/v1/tenants', ['name' => 'mailkern-rule', 'soft_bounces' => ['bounce_days' => 4, 'within_days' => 30]]);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('tenants.create', 201, $created->body);
        self::assertSame(['bounce_days' => 4, 'within_days' => 30], $created->data()['soft_bounces_effective']);
        $id = $created->data()['id'];

        $plain = $this->httpAs($op, 'POST', '/v1/tenants', ['name' => 'mailkern-plain']);
        self::assertSame(['bounce_days' => null, 'within_days' => null], $plain->data()['soft_bounces']);
        self::assertSame(['bounce_days' => 3, 'within_days' => 14], $plain->data()['soft_bounces_effective'], 'the default');

        $changed = $this->httpAs($op, 'PATCH', "/v1/tenants/$id", ['soft_bounces' => ['within_days' => 7]], ['If-Match' => '"v1"']);
        self::assertSame(200, $changed->status, $changed->body);
        $this->assertMatchesResponseSchema('tenants.update', 200, $changed->body);
        self::assertSame(['bounce_days' => 3, 'within_days' => 7], $changed->data()['soft_bounces_effective']);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'tenant.updated' AND detail LIKE '%soft_bounces%'"), 'the change is audited');

        $refused = $this->httpAs($op, 'PATCH', "/v1/tenants/$id", ['soft_bounces' => ['bounce_days' => 1]], ['If-Match' => '"v2"']);
        self::assertSame(422, $refused->status);
        $this->assertMatchesResponseSchema('tenants.update', 422, $refused->data());
        self::assertSame('/soft_bounces/bounce_days', $refused->data()['errors'][0]['pointer']);
        $tooMany = $this->httpAs($op, 'PATCH', "/v1/tenants/$id", ['soft_bounces' => ['bounce_days' => 10, 'within_days' => 9]], ['If-Match' => '"v2"']);
        self::assertSame([422, '/soft_bounces/bounce_days', 'range'], [$tooMany->status, $tooMany->data()['errors'][0]['pointer'], $tooMany->data()['errors'][0]['code']]);
    }

    public function testAParentSetsItsChildsRuleAndTheReasonIsInTheSuppressionsApi(): void
    {
        $parent = $this->tenant('mailkern-parent');
        $secret = $this->key($parent, Scope::ALL, 'mailkern-parent-key')['secret'];
        $created = $this->http('POST', "/v1/tenants/{$parent->publicId}/children", $secret, ['name' => 'mailkern-child', 'soft_bounces' => ['bounce_days' => 2, 'within_days' => 3]]);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('child_tenants.create', 201, $created->body);
        self::assertSame(['bounce_days' => 2, 'within_days' => 3], $created->data()['soft_bounces']);

        // soft_bounced is a reason like any other: listed, filtered and given by hand or by import.
        $base = "/v1/tenants/{$parent->publicId}/suppressions";
        $made = $this->http('POST', $base, $secret, ['email' => 'mailkern-full@example.org', 'reason' => 'soft_bounced']);
        self::assertSame(201, $made->status, $made->body);
        $this->assertMatchesResponseSchema('suppressions.create', 201, $made->body);
        $listed = $this->http('GET', $base, $secret, query: ['reason' => 'soft_bounced']);
        $this->assertMatchesResponseSchema('suppressions.list', 200, $listed->body);
        self::assertSame(['mailkern-full@example.org'], array_column($listed->data()['data'], 'email'));
    }

    public function testTheMcpToolsTakeTheRule(): void
    {
        $parent = $this->tenant('mailkern-parent');
        $actor = $this->key($parent, Scope::ALL, 'mailkern-parent-key')['actor'];
        $rpc = fn (string $method, array $params = []): array => json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => $method, 'params' => $params], $actor), JSON_THROW_ON_ERROR), true)['result'];
        $tools = array_column($rpc('tools/list')['tools'], null, 'name');
        foreach (['tenants_create', 'tenants_update', 'child_tenants_create', 'child_tenants_update'] as $tool) {
            $rule = $tools[$tool]['inputSchema']['properties']['soft_bounces'] ?? self::fail("$tool takes no soft_bounces");
            self::assertSame(['bounce_days', 'within_days'], array_keys($rule['properties']), $tool);
            self::assertSame([2, 30], [$rule['properties']['bounce_days']['minimum'], $rule['properties']['bounce_days']['maximum']]);
        }
        self::assertContains('soft_bounced', $tools['suppressions_create']['inputSchema']['properties']['reason']['enum']);

        $created = $rpc('tools/call', ['name' => 'child_tenants_create', 'arguments' => ['tenant' => $parent->publicId, 'name' => 'mailkern-mcp-child', 'soft_bounces' => ['bounce_days' => 5]]]);
        self::assertFalse($created['isError'] ?? false, json_encode($created));
        self::assertSame(['bounce_days' => 5, 'within_days' => 14], $created['structuredContent']['soft_bounces_effective']);
    }
}
