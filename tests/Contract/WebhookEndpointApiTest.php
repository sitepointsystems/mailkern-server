<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Fakes\FakeWebhookHttp;
use Mailkern\Tests\Support\AppTestCase;

/**
 * /v1/tenants/{tenant}/webhooks over HTTP, driven by a tenant's own API key: every operation against its
 * schema (endpoints, rotate secret, test event, deliveries and redeliver), and the refusals. Endpoints answer
 * through FakeWebhookHttp, by the URL's path.
 */
final class WebhookEndpointApiTest extends AppTestCase
{
    private FakeWebhookHttp $hooks;

    protected function setUp(): void
    {
        parent::setUp();
        $this->hooks = new FakeWebhookHttp();
        $this->services->useWebhookHttp($this->hooks);
    }

    public function testAKeyManagesTheWebhooksOfItsTenantThroughTheWholeLifecycle(): void
    {
        $tenant = $this->tenant();
        $admin = $this->key($tenant, Scope::ALL, 'Admin key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/webhooks";

        $created = $this->http('POST', $base, $admin, ['url' => 'http://127.0.0.1:9/ok', 'description' => 'Orders', 'event_types' => ['message.*']]);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('webhooks.create', 201, $created->data());
        self::assertSame('"v1"', $created->headers['ETag']);
        $id = $created->data()['webhook_endpoint']['id'];
        $secret = $created->data()['secret'];
        self::assertMatchesRegularExpression('/^whsec_[0-9a-f]{48}$/', $secret);
        self::assertSame(['active', ['message.*'], true], [$created->data()['webhook_endpoint']['state'], $created->data()['webhook_endpoint']['event_types'], $created->data()['webhook_endpoint']['active']]);

        $got = $this->http('GET', "$base/$id", $admin);
        self::assertSame(200, $got->status);
        $this->assertMatchesResponseSchema('webhooks.get', 200, $got->data());
        self::assertStringNotContainsString('whsec_', $got->body, 'The secret is shown once, at create.');
        self::assertStringNotContainsString('secret_current', $got->body);

        $list = $this->http('GET', $base, $admin, query: ['q' => 'Orders']);
        self::assertSame([$id], array_column($list->data()['data'], 'id'));
        $this->assertMatchesResponseSchema('webhooks.list', 200, $list->data());
        self::assertSame([], $this->http('GET', $base, $admin, query: ['delivery_state' => 'paused'])->data()['data']);

        $updated = $this->http('PATCH', "$base/$id", $admin, ['event_types' => ['message.hard_bounced'], 'paused' => true], ['If-Match' => $got->headers['ETag']]);
        self::assertSame(200, $updated->status, $updated->body);
        $this->assertMatchesResponseSchema('webhooks.update', 200, $updated->data());
        self::assertSame(['paused', ['message.hard_bounced'], 2, '"v2"'], [$updated->data()['state'], $updated->data()['event_types'], $updated->data()['version'], $updated->headers['ETag']]);
        self::assertSame([$id], array_column($this->http('GET', $base, $admin, query: ['delivery_state' => 'paused'])->data()['data'], 'id'));

        $rotated = $this->http('POST', "$base/$id/rotate-secret", $admin);
        self::assertSame(200, $rotated->status, $rotated->body);
        $this->assertMatchesResponseSchema('webhooks.rotate_secret', 200, $rotated->data());
        self::assertNotSame($secret, $rotated->data()['secret']);
        self::assertNotNull($rotated->data()['webhook_endpoint']['secret_rotated_at']);

        $test = $this->http('POST', "$base/$id/test", $admin);
        self::assertSame(200, $test->status, $test->body);
        $this->assertMatchesResponseSchema('webhooks.test', 200, $test->data());
        self::assertSame(['succeeded', 'webhook.test', 1, 200], [$test->data()['state'], $test->data()['event_type'], $test->data()['attempt'], $test->data()['response_status']]);
        self::assertSame($tenant->publicId, $test->data()['request_body']['tenant_id']);
        self::assertCount(2, explode(',', $this->hooks->requests[0]['headers']['Mailkern-Signature']), 'During the overlap both secrets sign.');
        $deliveryId = $test->data()['id'];

        $deliveries = $this->http('GET', "$base/$id/deliveries", $admin, query: ['state' => 'succeeded']);
        self::assertSame(200, $deliveries->status, $deliveries->body);
        $this->assertMatchesResponseSchema('webhook_deliveries.list', 200, $deliveries->data());
        self::assertSame([$deliveryId], array_column($deliveries->data()['data'], 'id'));
        self::assertSame([$deliveryId], array_column($this->http('GET', "$base/$id/deliveries", $admin, query: ['q' => $deliveryId])->data()['data'], 'id'));
        self::assertSame([], $this->http('GET', "$base/$id/deliveries", $admin, query: ['state' => 'exhausted'])->data()['data']);
        $delivery = $this->http('GET', "$base/$id/deliveries/$deliveryId", $admin);
        self::assertSame(200, $delivery->status);
        $this->assertMatchesResponseSchema('webhook_deliveries.get', 200, $delivery->data());
        self::assertSame(1, count($delivery->data()['attempts']));

        $redelivered = $this->http('POST', "$base/$id/deliveries/$deliveryId/redeliver", $admin);
        self::assertSame(202, $redelivered->status, $redelivered->body);
        $this->assertMatchesResponseSchema('webhook_deliveries.redeliver', 202, $redelivered->data());
        self::assertSame(['pending', $deliveryId, $test->data()['event_id']], [$redelivered->data()['state'], $redelivered->data()['redelivery_of'], $redelivered->data()['event_id']]);

        $deleted = $this->http('DELETE', "$base/$id", $admin);
        self::assertSame(200, $deleted->status);
        $this->assertMatchesResponseSchema('webhooks.delete', 200, $deleted->data());
        self::assertFalse($deleted->data()['active']);
        self::assertSame([$id], array_column($this->http('GET', $base, $admin, query: ['state' => 'deleted'])->data()['data'], 'id'));

        $restored = $this->http('POST', "$base/$id/restore", $admin);
        self::assertSame(200, $restored->status);
        $this->assertMatchesResponseSchema('webhooks.restore', 200, $restored->data());

        $this->http('DELETE', "$base/$id", $admin);
        $preview = $this->http('POST', "$base/$id/permanent-delete/preview", $admin);
        self::assertSame(200, $preview->status, $preview->body);
        $this->assertMatchesResponseSchema('webhooks.permanent_delete_preview', 200, $preview->data());
        self::assertSame(['webhook_delivery' => 2, 'signing_secret' => 1], array_column($preview->data()['will_delete'], 'count', 'type'));
        self::assertSame('Orders', $preview->data()['resource']['name']);
        $gone = $this->http('DELETE', "$base/$id/permanent", $admin, headers: ['Mailkern-Confirm' => $preview->data()['confirm_token']]);
        self::assertSame(204, $gone->status, $gone->body);
        $missing = $this->http('GET', "$base/$id", $admin);
        self::assertSame(404, $missing->status);
        $this->assertMatchesResponseSchema('webhooks.get', 404, $missing->data());
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries'));
    }

    public function testRefusalsMatchTheContract(): void
    {
        $tenant = $this->tenant();
        $admin = $this->key($tenant, Scope::ALL, 'Admin key')['secret'];
        $reader = $this->key($tenant, [Scope::WEBHOOKS_READ], 'Reader')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/webhooks";

        self::assertSame(401, $this->http('GET', $base)->status);
        $noScope = $this->http('POST', $base, $reader, ['url' => 'http://127.0.0.1:9/ok', 'event_types' => ['*']]);
        self::assertSame([403, 'missing_scope'], [$noScope->status, $noScope->data()['code']]);
        $this->assertMatchesResponseSchema('webhooks.create', 403, $noScope->data());

        foreach ([
            [['url' => 'https://10.0.0.8/hook', 'event_types' => ['*']], '/url', 'invalid_url'],
            [['url' => 'https://metadata.mailkern-test.example/hook', 'event_types' => ['*']], '/url', 'invalid_url'],
            [['url' => 'http://127.0.0.1:9/ok', 'event_types' => ['contact.created']], '/event_types/0', 'unknown_event'],
            [['url' => 'http://127.0.0.1:9/ok', 'event_types' => ['*'], 'secret' => 'whsec_mine'], '/secret', 'unknown_field'],
        ] as [$body, $pointer, $code]) {
            $bad = $this->http('POST', $base, $admin, $body);
            self::assertSame([422, $pointer, $code], [$bad->status, $bad->data()['errors'][0]['pointer'] ?? null, $bad->data()['errors'][0]['code'] ?? null], $bad->body);
            $this->assertMatchesResponseSchema('webhooks.create', 422, $bad->data());
        }
        self::assertSame(422, $this->http('GET', $base, $admin, query: ['delivery_state' => 'broken'])->status);

        $id = $this->http('POST', $base, $admin, ['url' => 'http://127.0.0.1:9/fail', 'event_types' => ['*']])->data()['webhook_endpoint']['id'];
        $noVersion = $this->http('PATCH', "$base/$id", $admin, ['description' => 'x']);
        self::assertSame(428, $noVersion->status);
        $this->assertMatchesResponseSchema('webhooks.update', 428, $noVersion->data());
        $badVersion = $this->http('PATCH', "$base/$id", $admin, ['description' => 'x'], ['If-Match' => '"v9"']);
        self::assertSame(412, $badVersion->status);
        $this->assertMatchesResponseSchema('webhooks.update', 412, $badVersion->data());
        $noRotate = $this->http('POST', "$base/$id/rotate-secret", $reader);
        self::assertSame([403, 'missing_scope'], [$noRotate->status, $noRotate->data()['code']]);
        self::assertSame(403, $this->http('POST', "$base/$id/test", $reader)->status);
        self::assertSame(403, $this->http('DELETE', "$base/$id", $reader)->status);
        self::assertSame(200, $this->http('GET', "$base/$id/deliveries", $reader)->status, 'Reading deliveries needs only read.');
        self::assertSame(422, $this->http('GET', "$base/$id/deliveries", $admin, query: ['state' => 'lost'])->status);
        self::assertSame(422, $this->http('GET', "$base/$id/deliveries", $admin, query: ['event_type' => 'message.lost'])->status);

        $failing = $this->http('POST', "$base/$id/test", $admin)->data();
        self::assertSame(['pending', 500], [$failing['state'], $failing['response_status']]);
        $notYet = $this->http('POST', "$base/$id/deliveries/{$failing['id']}/redeliver", $admin);
        self::assertSame([409, 'not_redeliverable'], [$notYet->status, $notYet->data()['code']]);
        $this->assertMatchesResponseSchema('webhook_deliveries.redeliver', 409, $notYet->data());
        self::assertSame(403, $this->http('POST', "$base/$id/deliveries/{$failing['id']}/redeliver", $reader)->status);

        self::assertSame(404, $this->http('GET', "$base/whk_00000000000000000000000000", $admin)->status);
        self::assertSame(404, $this->http('GET', "$base/$id/deliveries/whd_00000000000000000000000000", $admin)->status);
        $notDeleted = $this->http('POST', "$base/$id/restore", $admin);
        self::assertSame([409, 'not_deleted'], [$notDeleted->status, $notDeleted->data()['code']]);
        $this->assertMatchesResponseSchema('webhooks.restore', 409, $notDeleted->data());
        $previewLive = $this->http('POST', "$base/$id/permanent-delete/preview", $admin);
        self::assertSame([409, 'not_deleted'], [$previewLive->status, $previewLive->data()['code']]);

        $this->http('DELETE', "$base/$id", $admin);
        $deletedEdit = $this->http('PATCH', "$base/$id", $admin, ['description' => 'x'], ['If-Match' => '"v2"']);
        self::assertSame([409, 'deleted'], [$deletedEdit->status, $deletedEdit->data()['code']]);
        self::assertSame([409, 'deleted'], [$this->http('POST', "$base/$id/test", $admin)->status, $this->http('POST', "$base/$id/test", $admin)->data()['code']]);

        $noToken = $this->http('DELETE', "$base/$id/permanent", $admin);
        self::assertSame([428, 'confirmation_required'], [$noToken->status, $noToken->data()['code']]);
        $this->assertMatchesResponseSchema('webhooks.delete_permanently', 428, $noToken->data());
        $preview = $this->http('POST', "$base/$id/permanent-delete/preview", $admin)->data();
        // A delivery added after the preview changes what would be lost.
        $endpoint = $this->services->webhookEndpointRepository()->find($id);
        self::assertNotNull($endpoint);
        $this->services->webhookService()->createDelivery($endpoint, null, 'evt_late', 'message.delivered', '{}', $this->clock->now());
        $stale = $this->http('DELETE', "$base/$id/permanent", $admin, headers: ['Mailkern-Confirm' => $preview['confirm_token']]);
        self::assertSame([409, 'preview_stale'], [$stale->status, $stale->data()['code']]);
        $this->assertMatchesResponseSchema('webhooks.delete_permanently', 409, $stale->data());
    }
}
