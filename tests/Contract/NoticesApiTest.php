<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Notices over HTTP and MCP (#304): list (with a state filter), get and dismiss; every answer matches the
 * OpenAPI document, and the MCP tools come from the same operations.
 */
final class NoticesApiTest extends AppTestCase
{
    public function testListGetAndDismissMatchTheSchema(): void
    {
        $tenant = $this->tenant('mailkern-notices');
        $first = $this->notice($tenant, 'Orders');
        $second = $this->notice($tenant, '');
        $secret = $this->key($tenant, Scope::ALL, 'mailkern-key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/notices";

        $list = $this->http('GET', $base, $secret);
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatchesResponseSchema('notices.list', 200, $list->body);
        self::assertSame([$second, $first], array_column($list->data()['data'], 'id'), 'newest first');
        $item = $list->data()['data'][1];
        self::assertSame(['notice', 'webhook_endpoint_disabled', 'open', ['state' => 'pending', 'note' => null], null, null], [$item['object'], $item['kind'], $item['state'], $item['email'], $item['closed_at'], $item['closed_by']]);
        self::assertSame('webhook_endpoint', $item['subject']['type']);
        self::assertStringNotContainsString('mailkern-secret-token', $item['title'] . $item['body'], 'never the URL');

        $one = $this->http('GET', "$base/$first", $secret);
        $this->assertMatchesResponseSchema('notices.get', 200, $one->body);
        self::assertSame('Webhook endpoint "Orders" was disabled', $one->data()['title']);

        $dismissed = $this->http('POST', "$base/$first/dismiss", $secret);
        self::assertSame(200, $dismissed->status, $dismissed->body);
        $this->assertMatchesResponseSchema('notices.dismiss', 200, $dismissed->body);
        self::assertSame('dismissed', $dismissed->data()['state']);
        self::assertStringStartsWith('mailkern-key (mk_', (string) $dismissed->data()['closed_by'], 'who dismissed it');

        self::assertSame([$second], array_column($this->http('GET', $base, $secret, query: ['state' => 'open'])->data()['data'], 'id'));
        self::assertSame([$first], array_column($this->http('GET', $base, $secret, query: ['state' => 'dismissed'])->data()['data'], 'id'));
        $paged = $this->http('GET', $base, $secret, query: ['limit' => '1']);
        self::assertSame([$second], array_column($paged->data()['data'], 'id'));
        self::assertNotNull($paged->data()['next_cursor']);
        self::assertSame([$first], array_column($this->http('GET', $base, $secret, query: ['limit' => '1', 'cursor' => $paged->data()['next_cursor']])->data()['data'], 'id'), 'the next page');

        $bad = $this->http('GET', $base, $secret, query: ['state' => 'gone']);
        self::assertSame(422, $bad->status);
        $this->assertMatchesResponseSchema('notices.list', 422, $bad->body);
        $missing = $this->http('GET', "$base/ntc_00000000000000000000000000", $secret);
        self::assertSame(404, $missing->status);
        $this->assertMatchesResponseSchema('notices.get', 404, $missing->body);
    }

    public function testTheMcpTools(): void
    {
        $tenant = $this->tenant('mailkern-mcp');
        $id = $this->notice($tenant, 'Orders');
        $actor = $this->key($tenant, Scope::ALL, 'mailkern-key')['actor'];
        $rpc = fn (string $method, array $params = []): array => json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => $method, 'params' => $params], $actor), JSON_THROW_ON_ERROR), true)['result'];
        $tools = array_column($rpc('tools/list')['tools'], null, 'name');
        foreach (['notices_list', 'notices_get', 'notices_dismiss'] as $tool) {
            self::assertArrayHasKey($tool, $tools);
        }
        self::assertSame(['open', 'dismissed', 'resolved'], $tools['notices_list']['inputSchema']['properties']['state']['enum']);

        $listed = $rpc('tools/call', ['name' => 'notices_list', 'arguments' => ['tenant' => $tenant->publicId, 'state' => 'open']]);
        self::assertFalse($listed['isError'] ?? false, json_encode($listed));
        self::assertSame([$id], array_column($listed['structuredContent']['data'], 'id'));
        $dismissed = $rpc('tools/call', ['name' => 'notices_dismiss', 'arguments' => ['tenant' => $tenant->publicId, 'notice' => $id]]);
        self::assertFalse($dismissed['isError'] ?? false, json_encode($dismissed));
        self::assertSame('dismissed', $dismissed['structuredContent']['state']);
    }

    private function notice(Tenant $tenant, string $description): string
    {
        $owner = $this->actorFor($this->member($tenant, 'owner', 'mailkern-owner-' . bin2hex(random_bytes(3)) . '@example.com'));
        $endpoint = $this->services->webhookService()->create($owner, $tenant->publicId, ['url' => 'http://127.0.0.1:9/mailkern?token=mailkern-secret-token', 'description' => $description, 'event_types' => ['*']])['endpoint'];
        $this->tick();
        return $this->services->noticeService()->endpointDisabled($endpoint, 'Disabled after 50 consecutive failed deliveries.')->publicId;
    }
}
