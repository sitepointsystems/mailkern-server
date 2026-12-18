<?php

declare(strict_types=1);

namespace Mailkern\Tests\Isolation;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Fakes\FakeWebhookHttp;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FeedbackFixtures;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * Webhooks never cross tenants: an endpoint receives only its own tenant's events, and tenant B cannot read,
 * list, change, test, rotate, delete, restore, preview or erase tenant A's endpoints, nor read or redeliver
 * their deliveries, through the API, MCP or the admin UI.
 */
final class WebhookIsolationTest extends AppTestCase
{
    use SendingFixtures;
    use FeedbackFixtures;

    private FakeWebhookHttp $hooks;

    protected function setUp(): void
    {
        parent::setUp();
        $this->hooks = new FakeWebhookHttp();
        $this->services->useWebhookHttp($this->hooks);
    }

    public function testAnEndpointOnlyReceivesItsOwnTenantsEvents(): void
    {
        $mine = $this->tenant('Mine');
        $theirs = $this->tenant('Theirs');
        $this->readyToSend($mine);
        $owner = $this->actorFor($this->member($mine, 'owner', 'owner@example.com'));
        $theirOwner = $this->actorFor($this->member($theirs, 'owner', 'their-owner@example.com'));
        $this->services->webhookService()->create($owner, $mine->publicId, ['url' => 'http://127.0.0.1:9/mine/ok', 'event_types' => ['*']]);
        $this->services->webhookService()->create($theirOwner, $theirs->publicId, ['url' => 'http://127.0.0.1:9/theirs/ok', 'event_types' => ['*']]);

        $sent = $this->sendOne($owner, $mine, 'reader@example.org');
        // An event filed under the other tenant that names this tenant's message reaches nobody.
        $this->services->outbox()->publish($theirs->id, 'message.delivered', 'message', $sent['id'], [], $this->messageId($sent['id']));
        $this->services->outboxDispatcher()->dispatchBatch();
        $this->services->worker(['default'])->run(drain: true);

        self::assertSame(['http://127.0.0.1:9/mine/ok'], array_column($this->hooks->requests, 'url'));
        self::assertSame($mine->publicId, json_decode($this->hooks->requests[0]['body'], true)['tenant_id']);
        self::assertSame([$mine->id], array_map('intval', $this->db->column('SELECT tenant_id FROM webhook_deliveries')));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries d JOIN webhook_endpoints e ON e.id = d.endpoint_id WHERE e.tenant_id = ?', [$theirs->id]));
    }

    public function testTenantBCannotReachTenantAsEndpointsOrDeliveries(): void
    {
        $a = $this->tenant('Alpha');
        $b = $this->tenant('Beta');
        $keyA = $this->key($a, Scope::ALL, 'Alpha key')['secret'];
        $keyB = $this->key($b, Scope::ALL, 'Beta key');
        $created = $this->http('POST', "/v1/tenants/{$a->publicId}/webhooks", $keyA, ['url' => 'http://127.0.0.1:9/ok', 'description' => 'Alpha sink', 'event_types' => ['*']])->data();
        $id = $created['webhook_endpoint']['id'];
        $delivery = $this->http('POST', "/v1/tenants/{$a->publicId}/webhooks/$id/test", $keyA)->data()['id'];
        $deletedId = $this->http('POST', "/v1/tenants/{$a->publicId}/webhooks", $keyA, ['url' => 'http://127.0.0.1:9/ok', 'event_types' => ['*']])->data()['webhook_endpoint']['id'];
        $this->http('DELETE', "/v1/tenants/{$a->publicId}/webhooks/$deletedId", $keyA);
        $before = $this->db->rows('SELECT * FROM webhook_endpoints ORDER BY id');
        $requests = count($this->hooks->requests);

        foreach ([$a->publicId, $b->publicId] as $path) {
            // B's key on A's path: the tenant is not B's (404); on B's own path: the ids are not B's (404).
            $base = "/v1/tenants/$path/webhooks";
            $calls = [
                ['GET', "$base/$id", null, []],
                ['PATCH', "$base/$id", ['description' => 'Taken'], ['If-Match' => '"v1"']],
                ['DELETE', "$base/$id", null, []],
                ['POST', "$base/$deletedId/restore", null, []],
                ['POST', "$base/$deletedId/permanent-delete/preview", null, []],
                ['DELETE', "$base/$deletedId/permanent", null, ['Mailkern-Confirm' => 'x']],
                ['POST', "$base/$id/rotate-secret", null, []],
                ['POST', "$base/$id/test", null, []],
                ['GET', "$base/$id/deliveries", null, []],
                ['GET', "$base/$id/deliveries/$delivery", null, []],
                ['POST', "$base/$id/deliveries/$delivery/redeliver", null, []],
            ];
            foreach ($calls as [$method, $url, $body, $headers]) {
                $response = $this->http($method, $url, $keyB['secret'], $body, $headers);
                self::assertSame(404, $response->status, "$method $url: " . $response->body);
            }
        }
        self::assertSame([], $this->http('GET', "/v1/tenants/{$b->publicId}/webhooks", $keyB['secret'], query: ['state' => 'all'])->data()['data']);
        self::assertSame(404, $this->http('GET', "/v1/tenants/{$a->publicId}/webhooks", $keyB['secret'])->status);
        $tool = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'webhooks_get', 'arguments' => ['tenant' => $a->publicId, 'webhook' => $id]]], $keyB['actor']);
        self::assertTrue($tool['result']['isError'] ?? false);
        $tool = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'webhook_deliveries_redeliver', 'arguments' => ['tenant' => $b->publicId, 'webhook' => $id, 'delivery' => $delivery]]], $keyB['actor']);
        self::assertTrue($tool['result']['isError'] ?? false);

        $bOwner = $this->signIn($this->member($b, 'owner', 'beta-owner@example.com'));
        $pages = [
            "/tenants/{$a->publicId}/webhooks", "/tenants/{$a->publicId}/webhooks/$id", "/tenants/{$b->publicId}/webhooks/$id",
            "/tenants/{$b->publicId}/webhooks/$id/edit", "/tenants/{$a->publicId}/webhooks/$id/deliveries/$delivery",
            "/tenants/{$b->publicId}/webhooks/$id/deliveries/$delivery",
        ];
        foreach ($pages as $page) {
            self::assertSame(404, $this->browser($bOwner, 'GET', $page)->status, $page);
        }
        // A modal answers with the API's refusal inside it, and its form posts nothing of A's.
        foreach (["/tenants/{$b->publicId}/webhooks/$id/test", "/tenants/{$b->publicId}/webhooks/$id/rotate-secret", "/tenants/{$b->publicId}/webhooks/$id/deliveries/$delivery/redeliver"] as $modal) {
            $body = $this->browser($bOwner, 'GET', $modal)->body;
            self::assertStringContainsString('alert-error', $body, $modal);
            self::assertStringNotContainsString('Alpha sink', $body, $modal);
            self::assertStringNotContainsString('<form', $body, $modal);
        }
        foreach (["/tenants/{$b->publicId}/webhooks/$id/test", "/tenants/{$b->publicId}/webhooks/$id/rotate-secret", "/tenants/{$b->publicId}/webhooks/$id/pause", "/tenants/{$b->publicId}/webhooks/$id/deliveries/$delivery/redeliver"] as $post) {
            $this->browser($bOwner, 'POST', $post, ['_version' => '1']);
        }

        self::assertSame($before, $this->db->rows('SELECT * FROM webhook_endpoints ORDER BY id'), 'Nothing of A changed.');
        self::assertSame($requests, count($this->hooks->requests), 'Nothing was sent.');
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries'));
    }
}
