<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeSns;
use Mailkern\Tests\Fakes\FakeWebhookHttp;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FeedbackFixtures;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Webhooks\WebhookEndpoint;
use Mailkern\Webhooks\WebhookService;

/**
 * The webhook endpoint's own rules, the audit event of each operation and the relations of docs/PLAN.md
 * section 5: an endpoint's deliveries pause while it is soft-deleted and resume on restore, and go with it on
 * hard delete; a tenant's and a message's erasure take their deliveries along. Endpoints answer through
 * FakeWebhookHttp (by the URL's path), so these tests need no receiver.
 */
final class WebhookServiceTest extends AppTestCase
{
    use SendingFixtures;
    use FeedbackFixtures;

    private FakeWebhookHttp $http;

    protected function setUp(): void
    {
        parent::setUp();
        $this->http = new FakeWebhookHttp();
        $this->services->useWebhookHttp($this->http);
    }

    private function owner(Tenant $tenant): Actor
    {
        return $this->actorFor($this->member($tenant, 'owner'));
    }

    private function webhooks(): WebhookService
    {
        return $this->services->webhookService();
    }

    /** @param list<string> $types */
    private function endpoint(Actor $actor, Tenant $tenant, string $path = '/ok', array $types = ['*']): WebhookEndpoint
    {
        return $this->webhooks()->create($actor, $tenant->publicId, ['url' => 'http://127.0.0.1:9' . $path, 'event_types' => $types])['endpoint'];
    }

    private function deliver(WebhookEndpoint $endpoint, string $eventId): int
    {
        $current = $this->services->webhookEndpointRepository()->byId($endpoint->id);
        self::assertNotNull($current);
        $id = $this->webhooks()->createDelivery($current, null, $eventId, 'message.delivered', '{"id":"' . $eventId . '"}', $this->clock->now());
        $this->webhooks()->enqueueDelivery($id);
        return $id;
    }

    private function state(int $deliveryId): string
    {
        return (string) $this->db->value('SELECT state FROM webhook_deliveries WHERE id = ?', [$deliveryId]);
    }

    private function runDefault(): int
    {
        return $this->services->worker(['default'])->run(drain: true);
    }

    public function testSoftDeletePausesPendingDeliveriesAndRestoreResumesThem(): void
    {
        $tenant = $this->tenant();
        $owner = $this->owner($tenant);
        $endpoint = $this->endpoint($owner, $tenant);
        $first = $this->deliver($endpoint, 'evt_soft_1');
        $second = $this->deliver($endpoint, 'evt_soft_2');

        $deleted = $this->webhooks()->delete($owner, $tenant->publicId, $endpoint->publicId);
        self::assertTrue($deleted->isDeleted());
        self::assertSame(2, $deleted->deliveries['pending']);
        $this->runDefault();
        self::assertSame(['pending', 'pending'], [$this->state($first), $this->state($second)], 'Nothing is sent while the endpoint is deleted.');
        self::assertSame([], $this->http->requests);
        self::assertStringContainsString('deleted', (string) $this->db->value('SELECT error FROM webhook_deliveries WHERE id = ?', [$first]));
        self::assertSame(0, (int) $this->db->value('SELECT attempt FROM webhook_deliveries WHERE id = ?', [$first]), 'A paused delivery spends no attempt.');
        $this->clock->advance('PT2H');
        self::assertSame([], $this->webhooks()->dueDeliveryIds(), 'The retry task finds nothing of a deleted endpoint.');
        $this->services->outbox()->publish($tenant->id, 'message.delivered', 'message', 'msg_00000000000000000000000000', []);
        $this->services->outboxDispatcher()->dispatchBatch();
        self::assertSame(2, (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries'), 'A deleted endpoint gets no new deliveries.');

        $restored = $this->webhooks()->restore($owner, $tenant->publicId, $endpoint->publicId);
        self::assertFalse($restored->isDeleted());
        self::assertSame(2, $this->runDefault(), 'Restore sends what waited at once.');
        self::assertSame(['succeeded', 'succeeded'], [$this->state($first), $this->state($second)]);
        self::assertCount(2, $this->http->requests);
        $audit = $this->db->row("SELECT detail FROM audit_events WHERE action = 'webhook_endpoint.restored'");
        self::assertSame(2, json_decode((string) $audit['detail'], true)['resumed_deliveries']);
    }

    public function testHardDeleteCascadesDeliveries(): void
    {
        $tenant = $this->tenant();
        $owner = $this->owner($tenant);
        $endpoint = $this->endpoint($owner, $tenant);
        $kept = $this->endpoint($owner, $tenant);
        $this->deliver($endpoint, 'evt_hard_1');
        $this->runDefault();
        $this->deliver($endpoint, 'evt_hard_2');
        $this->deliver($kept, 'evt_hard_3');

        $this->assertRefused(fn () => $this->webhooks()->previewHardDelete($owner, $tenant->publicId, $endpoint->publicId), 409, 'not_deleted');
        $this->webhooks()->delete($owner, $tenant->publicId, $endpoint->publicId);
        $preview = $this->webhooks()->previewHardDelete($owner, $tenant->publicId, $endpoint->publicId);
        self::assertSame(['webhook_delivery' => 2, 'signing_secret' => 1], array_column($preview['will_delete'], 'count', 'type'));
        self::assertStringContainsString('1 still pending', $preview['will_delete'][0]['description']);
        self::assertSame([], $preview['blocked_by']);
        $this->assertRefused(fn () => $this->webhooks()->hardDelete($owner, $tenant->publicId, $endpoint->publicId, null), 428, 'confirmation_required');
        $this->webhooks()->hardDelete($owner, $tenant->publicId, $endpoint->publicId, $preview['confirm_token']);

        self::assertNull($this->services->webhookEndpointRepository()->find($endpoint->publicId));
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries'), 'The other endpoint keeps its delivery.');
        self::assertSame($kept->id, (int) $this->db->value('SELECT endpoint_id FROM webhook_deliveries'));
        $erased = $this->db->row("SELECT detail FROM audit_events WHERE action = 'webhook_endpoint.erased'");
        self::assertNotNull($erased);
        self::assertStringNotContainsString('whsec_', (string) $erased['detail']);
    }

    public function testEachOperationIsAuditedAndTheSecretNeverIs(): void
    {
        $tenant = $this->tenant();
        $owner = $this->owner($tenant);
        $created = $this->webhooks()->create($owner, $tenant->publicId, ['url' => 'http://127.0.0.1:9/ok', 'description' => 'Orders', 'event_types' => ['message.*']]);
        $endpoint = $created['endpoint'];
        $updated = $this->webhooks()->update($owner, $tenant->publicId, $endpoint->publicId, 1, ['description' => 'Orders and bounces', 'event_types' => ['message.hard_bounced', 'message.complained']]);
        $rotated = $this->webhooks()->rotateSecret($owner, $tenant->publicId, $endpoint->publicId);
        $test = $this->webhooks()->test($owner, $tenant->publicId, $endpoint->publicId);
        $redelivered = $this->webhooks()->redeliver($owner, $tenant->publicId, $endpoint->publicId, $test->publicId);
        $this->webhooks()->delete($owner, $tenant->publicId, $endpoint->publicId);
        $this->webhooks()->restore($owner, $tenant->publicId, $endpoint->publicId);

        self::assertSame(['message.hard_bounced', 'message.complained'], $updated->eventTypes);
        self::assertSame([2, 3], [$updated->version, $rotated['endpoint']->version]);
        self::assertSame('succeeded', $test->state);
        self::assertSame($test->publicId, $redelivered->redeliveryOf);
        self::assertSame(
            ['webhook_endpoint.created', 'webhook_endpoint.updated', 'webhook_endpoint.secret_rotated', 'webhook_endpoint.tested', 'webhook_delivery.redelivered', 'webhook_endpoint.deleted', 'webhook_endpoint.restored'],
            array_values(array_filter(array_map('strval', $this->db->column('SELECT action FROM audit_events ORDER BY id')), static fn (string $a): bool => str_starts_with($a, 'webhook'))),
        );
        $details = implode("\n", array_map('strval', $this->db->column('SELECT detail FROM audit_events')));
        self::assertStringNotContainsString($created['secret'], $details);
        self::assertStringNotContainsString($rotated['secret'], $details);
        self::assertStringNotContainsString('whsec_', $details);
    }

    public function testUpdateNeedsTheVersionAndALiveEndpoint(): void
    {
        $tenant = $this->tenant();
        $owner = $this->owner($tenant);
        $endpoint = $this->endpoint($owner, $tenant);
        $this->assertRefused(fn () => $this->webhooks()->update($owner, $tenant->publicId, $endpoint->publicId, null, ['description' => 'x']), 428, 'version_required');
        $this->assertRefused(fn () => $this->webhooks()->update($owner, $tenant->publicId, $endpoint->publicId, 7, ['description' => 'x']), 412, 'version_mismatch');
        $this->assertRefused(fn () => $this->webhooks()->update($owner, $tenant->publicId, $endpoint->publicId, 1, ['url' => 'https://192.168.0.10/hook']), 422, 'validation_failed');
        $same = $this->webhooks()->update($owner, $tenant->publicId, $endpoint->publicId, 1, ['url' => $endpoint->url]);
        self::assertSame(1, $same->version, 'Nothing changed, nothing saved.');
        $this->webhooks()->delete($owner, $tenant->publicId, $endpoint->publicId);
        $this->assertRefused(fn () => $this->webhooks()->update($owner, $tenant->publicId, $endpoint->publicId, 2, ['description' => 'x']), 409, 'deleted');
        $this->assertRefused(fn () => $this->webhooks()->rotateSecret($owner, $tenant->publicId, $endpoint->publicId), 409, 'deleted');
        $this->assertRefused(fn () => $this->webhooks()->test($owner, $tenant->publicId, $endpoint->publicId), 409, 'deleted');
        $this->assertRefused(fn () => $this->webhooks()->restore($owner, $tenant->publicId, $this->endpoint($owner, $tenant)->publicId), 409, 'not_deleted');
    }

    public function testATenantHasAtMostFiftyEndpoints(): void
    {
        $tenant = $this->tenant();
        $owner = $this->owner($tenant);
        for ($i = 0; $i < WebhookService::MAX_ENDPOINTS; $i++) {
            $last = $this->endpoint($owner, $tenant);
        }
        $this->assertRefused(fn () => $this->endpoint($owner, $tenant), 409, 'limit_reached');
        $this->webhooks()->delete($owner, $tenant->publicId, $last->publicId);
        self::assertTrue($this->endpoint($owner, $tenant)->delivers(), 'A deleted endpoint does not count.');
    }

    public function testRedeliverOnlyAFinishedDelivery(): void
    {
        $tenant = $this->tenant();
        $owner = $this->owner($tenant);
        $endpoint = $this->endpoint($owner, $tenant, '/fail');
        $test = $this->webhooks()->test($owner, $tenant->publicId, $endpoint->publicId);
        self::assertSame(['pending', 1, 500], [$test->state, $test->attempt, $test->responseStatus]);
        $this->assertRefused(fn () => $this->webhooks()->redeliver($owner, $tenant->publicId, $endpoint->publicId, $test->publicId), 409, 'not_redeliverable');
        $other = $this->endpoint($owner, $tenant);
        $this->assertRefused(fn () => $this->webhooks()->delivery($owner, $tenant->publicId, $other->publicId, $test->publicId), 404, 'not_found');
    }

    public function testATenantsSoftDeleteHoldsItsDeliveriesAndItsErasureCascadesThem(): void
    {
        $tenant = $this->tenant();
        $owner = $this->owner($tenant);
        $endpoint = $this->endpoint($owner, $tenant);
        $id = $this->deliver($endpoint, 'evt_tenant_1');
        $operator = $this->operatorActor();
        $this->services->tenantService()->delete($operator, $tenant->publicId);
        $this->runDefault();
        self::assertSame('pending', $this->state($id), 'No deliveries are attempted for a deleted tenant.');
        self::assertSame([], $this->http->requests);
        self::assertSame([], $this->webhooks()->endpointsFor($tenant->id, 'message.delivered'));

        $preview = $this->services->tenantService()->previewHardDelete($operator, $tenant->publicId);
        $counts = array_column($preview['will_delete'], 'count', 'type');
        self::assertSame([1, 1], [$counts['webhook_endpoint'], $counts['webhook_delivery']]);
        $this->services->tenantService()->hardDelete($operator, $tenant->publicId, $preview['confirm_token']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM webhook_endpoints') + (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries'));
    }

    public function testFeedbackReachesTheEndpointAndErasingTheMessageCascadesItsDeliveries(): void
    {
        $tenant = $this->tenant();
        $setup = $this->readyToSend($tenant);
        $this->useFakeSns();
        $owner = $this->owner($tenant);
        $this->endpoint($owner, $tenant, '/ok', ['message.hard_bounced', 'message.delivered']);
        $sent = $this->sendOne($owner, $tenant, 'gone@example.org');
        $this->feedback($setup['connection_id'], FakeSns::sesEvent('Send', $sent['ses_id'], $sent['id'], 'gone@example.org'));
        $this->feedback($setup['connection_id'], FakeSns::sesEvent('Bounce', $sent['ses_id'], $sent['id'], 'gone@example.org'));
        self::assertSame(['message.accepted', 'message.hard_bounced'], array_map('strval', $this->db->column('SELECT event_type FROM outbox_events ORDER BY id')), "SES's Send report is not published again.");
        $this->services->outboxDispatcher()->dispatchBatch();
        $this->runDefault();
        self::assertCount(1, $this->http->requests);
        $body = json_decode($this->http->requests[0]['body'], true);
        self::assertSame('message.hard_bounced', $body['type']);
        self::assertSame(['message', $sent['id'], 'gone@example.org'], [$body['data']['object']['type'], $body['data']['object']['id'], $body['data']['message']['to']]);
        self::assertSame('General', $body['data']['detail']['bounce_subtype'] ?? null, "SES's report is in the event's detail.");

        $messages = $this->services->messageService();
        $messages->delete($owner, $tenant->publicId, $sent['id']);
        $preview = $messages->previewHardDelete($owner, $tenant->publicId, $sent['id']);
        self::assertSame(1, array_column($preview['will_delete'], 'count', 'type')['webhook_delivery']);
        $messages->hardDelete($owner, $tenant->publicId, $sent['id'], $preview['confirm_token']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries'));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM outbox_events'));
    }
}
