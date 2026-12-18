<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Fakes\FakeWebhookHttp;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The webhook tools: every one is listed with its schema and succeeds for a tenant's owner;
 * webhooks_delete_permanently without a token changes nothing and returns the preview; the secret appears only
 * in the answers of create and rotate.
 */
final class WebhookEndpointMcpTest extends AppTestCase
{
    private const array TOOLS = [
        'webhooks_list', 'webhooks_create', 'webhooks_get', 'webhooks_update', 'webhooks_delete', 'webhooks_restore',
        'webhooks_rotate_secret', 'webhooks_test', 'webhooks_delete_permanently',
        'webhook_deliveries_list', 'webhook_deliveries_get', 'webhook_deliveries_redeliver',
    ];

    protected function setUp(): void
    {
        parent::setUp();
        $this->services->useWebhookHttp(new FakeWebhookHttp());
    }

    public function testEveryToolIsListedWithItsSchema(): void
    {
        $tools = array_column($this->rpc(Actor::system(), 'tools/list')['result']['tools'], null, 'name');
        foreach (self::TOOLS as $tool) {
            self::assertArrayHasKey($tool, $tools);
            self::assertSame('object', $tools[$tool]['inputSchema']['type'], $tool);
            self::assertContains('tenant', $tools[$tool]['inputSchema']['required'], $tool);
        }
        self::assertArrayNotHasKey('webhooks_permanent_delete_preview', $tools);
        self::assertSame(['tenant', 'url', 'event_types'], $tools['webhooks_create']['inputSchema']['required']);
        self::assertArrayNotHasKey('secret', $tools['webhooks_create']['inputSchema']['properties']);
        self::assertSame(['tenant', 'webhook', 'delivery'], $tools['webhook_deliveries_redeliver']['inputSchema']['required']);
    }

    public function testAnOwnerManagesWebhooksThroughTheTools(): void
    {
        $tenant = $this->tenant();
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $t = $tenant->publicId;

        $created = $this->tool($owner, 'webhooks_create', ['tenant' => $t, 'url' => 'http://127.0.0.1:9/ok', 'description' => 'Agent sink', 'event_types' => ['message.delivered']]);
        self::assertFalse($created['isError'], json_encode($created));
        $id = $created['structuredContent']['webhook_endpoint']['id'];
        self::assertMatchesRegularExpression('/^whsec_[0-9a-f]{48}$/', $created['structuredContent']['secret']);
        self::assertSame('invalid_url', $this->tool($owner, 'webhooks_create', ['tenant' => $t, 'url' => 'https://192.168.1.1/x', 'event_types' => ['*']])['structuredContent']['errors'][0]['code']);

        self::assertSame([$id], array_column($this->tool($owner, 'webhooks_list', ['tenant' => $t])['structuredContent']['data'], 'id'));
        $got = $this->tool($owner, 'webhooks_get', ['tenant' => $t, 'webhook' => $id]);
        self::assertStringNotContainsString('whsec_', json_encode($got));
        self::assertSame('paused', $this->tool($owner, 'webhooks_update', ['tenant' => $t, 'webhook' => $id, 'version' => 1, 'paused' => true])['structuredContent']['state']);
        $rotated = $this->tool($owner, 'webhooks_rotate_secret', ['tenant' => $t, 'webhook' => $id]);
        self::assertNotSame($created['structuredContent']['secret'], $rotated['structuredContent']['secret']);

        $test = $this->tool($owner, 'webhooks_test', ['tenant' => $t, 'webhook' => $id]);
        self::assertSame('succeeded', $test['structuredContent']['state']);
        $delivery = $test['structuredContent']['id'];
        self::assertSame([$delivery], array_column($this->tool($owner, 'webhook_deliveries_list', ['tenant' => $t, 'webhook' => $id])['structuredContent']['data'], 'id'));
        self::assertSame('webhook.test', $this->tool($owner, 'webhook_deliveries_get', ['tenant' => $t, 'webhook' => $id, 'delivery' => $delivery])['structuredContent']['event_type']);
        self::assertSame($delivery, $this->tool($owner, 'webhook_deliveries_redeliver', ['tenant' => $t, 'webhook' => $id, 'delivery' => $delivery])['structuredContent']['redelivery_of']);

        self::assertFalse($this->tool($owner, 'webhooks_delete', ['tenant' => $t, 'webhook' => $id])['structuredContent']['active']);
        self::assertTrue($this->tool($owner, 'webhooks_restore', ['tenant' => $t, 'webhook' => $id])['structuredContent']['active']);
        $this->tool($owner, 'webhooks_delete', ['tenant' => $t, 'webhook' => $id]);
        $preview = $this->tool($owner, 'webhooks_delete_permanently', ['tenant' => $t, 'webhook' => $id]);
        self::assertSame(['type' => 'webhook_endpoint', 'id' => $id, 'name' => 'Agent sink'], $preview['structuredContent']['resource']);
        self::assertSame(2, (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries'), 'The first call changes nothing.');
        $done = $this->tool($owner, 'webhooks_delete_permanently', ['tenant' => $t, 'webhook' => $id, 'confirm_token' => $preview['structuredContent']['confirm_token']]);
        self::assertSame(['status' => 204], $done['structuredContent']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM webhook_endpoints') + (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries'));

        $viewer = $this->actorFor($this->member($tenant, 'viewer'));
        self::assertSame('missing_scope', $this->tool($viewer, 'webhooks_create', ['tenant' => $t, 'url' => 'http://127.0.0.1:9/ok', 'event_types' => ['*']])['structuredContent']['code']);
        self::assertSame([], $this->tool($viewer, 'webhooks_list', ['tenant' => $t])['structuredContent']['data']);
    }

    /** @return array<string, mixed> */
    private function rpc(Actor $actor, string $method, array $params = []): array
    {
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => $method, 'params' => $params], $actor);
        self::assertIsArray($answer);
        return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true, 64, JSON_THROW_ON_ERROR);
    }

    /** @return array<string, mixed> */
    private function tool(Actor $actor, string $name, array $arguments): array
    {
        $answer = $this->rpc($actor, 'tools/call', ['name' => $name, 'arguments' => $arguments]);
        self::assertArrayHasKey('result', $answer, json_encode($answer));
        return $answer['result'];
    }
}
