<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Db\ListQuery;
use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Webhooks\WebhookEndpoint;

/**
 * The SQL of webhook_endpoints (create, read, list with its filters and both states, cursor paging, update
 * with the version check, soft delete, restore, hard delete; endpoints have no live-row unique key: a tenant
 * may point two endpoints at one URL) and of webhook_deliveries (one original per endpoint and event, append
 * only, what is due).
 */
final class WebhookEndpointRepositoryTest extends AppTestCase
{
    private function add(int $tenantId, string $url, string $state = 'active', string $description = ''): WebhookEndpoint
    {
        $this->tick();
        return $this->services->webhookEndpointRepository()->create([
            'url' => $url, 'description' => $description, 'event_types' => '["*"]', 'secret_current_encrypted' => 'x', 'state' => $state, 'failure_streak' => 0,
        ], Actor::system(), $tenantId);
    }

    public function testTheResourceRowsLifecycle(): void
    {
        $repo = $this->services->webhookEndpointRepository();
        $tenant = $this->tenant();
        $other = $this->tenant('Other');
        $a = $this->add($tenant->id, 'https://a.example/hook', description: 'Orders');
        $b = $this->add($tenant->id, 'https://b.example/hook', 'paused');
        $c = $this->add($tenant->id, 'https://a.example/hook');
        $this->add($other->id, 'https://a.example/hook');

        self::assertMatchesRegularExpression('/^whk_[0-9A-Z]{26}$/', $a->publicId);
        self::assertSame(['https://a.example/hook', 'Orders', ['*'], 'active', 1, 'system'], [$a->url, $a->description, $a->eventTypes, $a->state, $a->version, $a->createdByLabel]);
        self::assertSame(['pending' => 0, 'succeeded' => 0, 'exhausted' => 0], $a->deliveries);
        self::assertSame($a->publicId, $repo->find($a->publicId, $tenant->id)?->publicId);
        self::assertNull($repo->find($a->publicId, $other->id), "Another tenant's id finds nothing.");

        $ids = static fn (iterable $page): array => array_map(static fn (WebhookEndpoint $e): string => $e->publicId, $page);
        self::assertSame([$c->publicId, $b->publicId, $a->publicId], $ids($repo->list(new ListQuery(), $tenant->id)->items), 'Newest first, own tenant only.');
        self::assertSame([$b->publicId], $ids($repo->list(new ListQuery(), $tenant->id, ['state' => 'paused'])->items));
        self::assertSame([$a->publicId], $ids($repo->list(new ListQuery(search: 'Orders'), $tenant->id)->items));
        self::assertSame([$b->publicId], $ids($repo->list(new ListQuery(search: 'b.example'), $tenant->id)->items));
        $first = $repo->list(new ListQuery(limit: 2), $tenant->id);
        self::assertSame([$c->publicId, $b->publicId], $ids($first->items));
        self::assertSame([$a->publicId], $ids($repo->list(new ListQuery(limit: 2, cursor: $first->nextCursor), $tenant->id)->items));

        self::assertTrue($repo->update($a->id, 1, ['description' => 'Orders v2']));
        self::assertFalse($repo->update($a->id, 1, ['description' => 'Stale']), 'A stale version changes nothing.');
        self::assertSame(['Orders v2', 2], [$repo->byId($a->id)?->description, $repo->byId($a->id)?->version]);
        $repo->record($a->id, ['failure_streak' => 3]);
        self::assertSame([3, 2], [$repo->byId($a->id)?->failureStreak, $repo->byId($a->id)?->version], 'Delivery facts do not move the version a person edits against.');

        $repo->softDelete($c->id, Actor::system());
        self::assertSame([$b->publicId, $a->publicId], $ids($repo->list(new ListQuery(), $tenant->id)->items));
        self::assertSame([$c->publicId], $ids($repo->list(new ListQuery('deleted'), $tenant->id)->items));
        self::assertSame(3, count($repo->list(new ListQuery('all'), $tenant->id)->items));
        self::assertSame(2, $repo->countLive($tenant->id));
        self::assertSame([$a->id], array_map(static fn (WebhookEndpoint $e): int => $e->id, $repo->delivering($tenant->id)), 'Only active, live endpoints take events.');
        $repo->restore($c->id);
        self::assertFalse($repo->byId($c->id)?->isDeleted());
        $repo->hardDelete($c->id);
        self::assertNull($repo->byId($c->id));
        $this->services->tenantService()->delete($this->operatorActor(), $tenant->publicId);
        self::assertSame([], $repo->delivering($tenant->id), "A deleted tenant's endpoints take no events.");
    }

    public function testDeliveriesAreAppendedOncePerEventAndOnlyMoveWhilePending(): void
    {
        $tenant = $this->tenant();
        $endpoint = $this->add($tenant->id, 'https://a.example/hook');
        $paused = $this->add($tenant->id, 'https://b.example/hook', 'paused');
        $repo = $this->services->webhookDeliveryRepository();
        $now = $this->clock->now();

        $id = $repo->add($endpoint, null, 'evt_1', 'message.delivered', '{"to":"a@example.org"}', $now, 'Mailkern');
        self::assertSame($id, $repo->add($endpoint, null, 'evt_1', 'message.delivered', '{"to":"a@example.org"}', $now, 'Mailkern'), 'One original delivery per endpoint and event.');
        $this->tick();
        $again = $repo->add($endpoint, null, 'evt_1', 'message.delivered', '{"to":"a@example.org"}', $now, 'Pat', 'whd_00000000000000000000000000');
        self::assertNotSame($id, $again, 'A redelivery is a new delivery of the same event.');
        $held = $repo->add($paused, null, 'evt_1', 'message.delivered', '{}', $now, 'Mailkern');

        $delivery = $repo->byId($id);
        self::assertNotNull($delivery);
        self::assertSame(['pending', 0, '{"to":"a@example.org"}', $endpoint->publicId], [$delivery->state, $delivery->attempt, $delivery->requestBody, $delivery->endpointPublicId]);
        self::assertStringNotContainsString('a@example.org', (string) $this->db->value('SELECT request_body_encrypted FROM webhook_deliveries WHERE id = ?', [$id]));
        self::assertEqualsCanonicalizing([$id, $again], $repo->dueIds(10), 'Due: pending, of an active endpoint.');
        self::assertNotContains($held, $repo->dueIds(10));

        self::assertTrue($repo->recordAttempt($id, ['state' => 'succeeded', 'attempt' => 1, 'response_status' => 200], ['attempt' => 1, 'at' => $this->db->now(), 'status' => 200, 'latency_ms' => 5, 'error' => null]));
        self::assertFalse($repo->recordAttempt($id, ['state' => 'pending', 'attempt' => 0], null), 'A finished delivery never moves again.');
        $done = $repo->byId($id);
        self::assertSame(['succeeded', 1, 200], [$done?->state, $done?->attempt, $done?->attempts[0]['status']]);

        $page = $repo->list($tenant->id, $endpoint->id, 1, null, null, null);
        self::assertSame([$again], array_map(static fn ($d): int => $d->id, $page->items));
        self::assertSame([$id], array_map(static fn ($d): int => $d->id, $repo->list($tenant->id, $endpoint->id, 1, $page->nextCursor, null, null)->items));
        self::assertSame([$id], array_map(static fn ($d): int => $d->id, $repo->list($tenant->id, $endpoint->id, 10, null, 'succeeded', null)->items));
        self::assertSame([], $repo->list($tenant->id, $endpoint->id, 10, null, null, 'message.bounced')->items);
        self::assertSame([], $repo->list($this->tenant('Other')->id, $endpoint->id, 10, null, null, null)->items, "Another tenant's id lists nothing.");
        self::assertSame(['all' => 2, 'pending' => 1], $repo->countsOfEndpoint($endpoint->id));
        self::assertSame([$held], $repo->resume($paused->id));
    }
}
