<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FeedbackFixtures;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Tests\Support\WebhookReceiver;
use Mailkern\Webhooks\WebhookEndpoint;
use Mailkern\Webhooks\WebhookRetryTask;
use Mailkern\Webhooks\WebhookService;
use Mailkern\Webhooks\WebhookSigner;

/**
 * Copied from HeySender (tests/Integration/WebhookTest, commit 8e7b90f): deliveries go over real HTTP, through
 * the curl client, to a receiver this test runs on 127.0.0.1 (the only address the test environment lets
 * through). Changes: tenants for workspaces, Mailkern's message events for HeySender's contact events, the
 * resource contract's update ("paused") for pause and resume, and redeliver (a new delivery) for replay.
 */
final class WebhookTest extends AppTestCase
{
    use SendingFixtures;
    use FeedbackFixtures;

    public static function setUpBeforeClass(): void
    {
        WebhookReceiver::start();
    }

    public static function tearDownAfterClass(): void
    {
        WebhookReceiver::stop();
    }

    protected function setUp(): void
    {
        parent::setUp();
        WebhookReceiver::reset();
    }

    private function owner(Tenant $tenant): Actor
    {
        return $this->actorFor($this->member($tenant, 'owner'));
    }

    private function webhooks(): WebhookService
    {
        return $this->services->webhookService();
    }

    private function endpointRow(string $publicId): WebhookEndpoint
    {
        $endpoint = $this->services->webhookEndpointRepository()->find($publicId);
        self::assertNotNull($endpoint);
        return $endpoint;
    }

    /** @return array<string, mixed> */
    private function deliveryRow(int $id): array
    {
        return $this->db->row('SELECT * FROM webhook_deliveries WHERE id = ?', [$id]) ?? [];
    }

    public function testEventFlowsThroughOutboxToSignedDelivery(): void
    {
        $tenant = $this->tenant();
        $this->readyToSend($tenant);
        $owner = $this->owner($tenant);
        $created = $this->webhooks()->create($owner, $tenant->publicId, ['url' => WebhookReceiver::url('/ok'), 'description' => 'Test sink', 'event_types' => ['message.accepted']]);
        $secret = $created['secret'];
        self::assertMatchesRegularExpression('/^whsec_[0-9a-f]{48}$/', $secret);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM webhook_endpoints WHERE secret_current_encrypted LIKE ?', ['%' . $secret . '%']), 'The secret is never stored in clear.');

        $sent = $this->sendOne($owner, $tenant, 'reader@example.org');
        $eventId = (string) $this->db->value("SELECT event_id FROM outbox_events WHERE event_type = 'message.accepted'");
        self::assertSame(['message.accepted'], array_map('strval', $this->db->column('SELECT event_type FROM outbox_events')), 'The queued step is internal: only the acceptance is published.');
        self::assertNull($this->db->value("SELECT payload FROM outbox_events WHERE payload LIKE '%reader@example.org%'"), 'The outbox row holds no address.');
        $this->services->outbox()->publish($tenant->id, 'message.delivered', 'message', $sent['id'], [], $this->messageId($sent['id']));

        self::assertSame(['dispatched' => 2, 'failed' => 0], $this->services->outboxDispatcher()->dispatchBatch());
        $deliveries = $this->db->rows('SELECT * FROM webhook_deliveries');
        self::assertCount(1, $deliveries, 'Only the subscribed type produces a delivery.');
        self::assertSame('pending', $deliveries[0]['state']);
        self::assertSame($eventId, $deliveries[0]['event_id']);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM jobs WHERE type = 'webhook.deliver'"));
        self::assertStringNotContainsString('reader@example.org', (string) $deliveries[0]['request_body_encrypted'], 'The body is stored encrypted.');

        self::assertSame(1, $this->services->worker(['default'])->run(drain: true));
        $delivery = $this->deliveryRow((int) $deliveries[0]['id']);
        self::assertSame('succeeded', $delivery['state']);
        self::assertSame(200, (int) $delivery['response_status']);
        self::assertSame(1, (int) $delivery['attempt']);
        self::assertStringContainsString('received', (string) $delivery['response_excerpt']);
        $received = WebhookReceiver::received();
        self::assertCount(1, $received);
        $request = $received[0];
        self::assertSame('/ok', $request['path']);
        self::assertSame($eventId, $request['headers']['mailkern-event-id']);
        self::assertSame('message.accepted', $request['headers']['mailkern-event-type']);
        self::assertSame('Mailkern-Webhooks/1.0', $request['headers']['user-agent']);
        $timestamp = (string) $request['headers']['mailkern-timestamp'];
        self::assertSame((string) $this->clock->now()->getTimestamp(), $timestamp);
        self::assertTrue(WebhookSigner::verify($secret, $timestamp, (string) $request['body'], (string) $request['headers']['mailkern-signature'], 300, (int) $timestamp));
        $body = json_decode((string) $request['body'], true);
        self::assertSame(['id', 'type', 'version', 'created_at', 'tenant_id', 'data'], array_keys($body));
        self::assertSame($tenant->publicId, $body['tenant_id']);
        self::assertSame(['type' => 'message', 'id' => $sent['id']], $body['data']['object']);
        self::assertSame('reader@example.org', $body['data']['message']['to']);
        self::assertSame('news@news-published.example', $body['data']['message']['from']);
        self::assertNotNull($this->endpointRow($created['endpoint']->publicId)->lastSuccessAt);

        // Dispatching the same outbox event again does not create a second delivery.
        $this->db->update('outbox_events', ['state' => 'pending', 'next_attempt_at' => $this->db->now()], ['event_id' => $eventId]);
        $this->services->outboxDispatcher()->dispatchBatch();
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries'));
    }

    public function testFailureRetriesThenExhaustsAndDisablesTheEndpoint(): void
    {
        $tenant = $this->tenant();
        $owner = $this->owner($tenant);
        $webhooks = $this->webhooks();
        $endpoint = $webhooks->create($owner, $tenant->publicId, ['url' => WebhookReceiver::url('/fail'), 'event_types' => ['*']])['endpoint'];
        $deliveryId = $webhooks->createDelivery($endpoint, null, 'evt_fail_1', 'message.delivered', '{"id":"evt_fail_1"}', $this->clock->now());
        self::assertSame('pending', $webhooks->send($deliveryId));
        $row = $this->deliveryRow($deliveryId);
        self::assertSame(1, (int) $row['attempt']);
        self::assertSame(500, (int) $row['response_status']);
        self::assertStringContainsString('500', (string) $row['error']);
        self::assertGreaterThan($this->db->now(), (string) $row['next_attempt_at'], 'Backoff scheduled.');
        self::assertSame([], $webhooks->dueDeliveryIds(), 'Not due yet.');
        $this->clock->advance('PT2M');
        self::assertSame([$deliveryId], $webhooks->dueDeliveryIds());
        (new WebhookRetryTask($webhooks))->run($this->clock->now());
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM jobs WHERE type = 'webhook.deliver' AND state = 'queued'"), 'The retry task enqueued the job.');
        for ($i = 2; $i <= WebhookService::MAX_ATTEMPTS; $i++) {
            $this->clock->advance('PT1H');
            $webhooks->send($deliveryId);
        }
        $row = $this->deliveryRow($deliveryId);
        self::assertSame('exhausted', $row['state']);
        self::assertSame(WebhookService::MAX_ATTEMPTS, (int) $row['attempt']);
        self::assertCount(WebhookService::MAX_ATTEMPTS, json_decode((string) $row['attempts_log'], true), 'Every attempt is on record.');
        self::assertCount(WebhookService::MAX_ATTEMPTS, WebhookReceiver::received());
        self::assertSame('exhausted', $webhooks->send($deliveryId), 'An exhausted delivery is not sent again.');
        self::assertSame('active', $this->endpointRow($endpoint->publicId)->state, 'Eight failures in seven hours do not disable.');

        // Continuous failure beyond three days disables the endpoint.
        $second = $webhooks->createDelivery($this->endpointRow($endpoint->publicId), null, 'evt_fail_2', 'message.delivered', '{}', $this->clock->now());
        $this->clock->advance('P3DT1H');
        self::assertSame('pending', $webhooks->send($second));
        $disabled = $this->endpointRow($endpoint->publicId);
        self::assertSame('disabled', $disabled->state, 'Failing since the first attempt, more than three days ago.');
        self::assertStringContainsString('three days', (string) $disabled->disabledReason);
        self::assertSame('pending', $webhooks->send($second), 'A disabled endpoint holds deliveries.');
        self::assertStringContainsString('disabled', (string) $this->deliveryRow($second)['error']);
        self::assertContains('webhook_endpoint.disabled', array_map('strval', $this->db->column('SELECT action FROM audit_events')));
        self::assertSame([], $webhooks->dueDeliveryIds(), 'Nothing of a disabled endpoint is due.');

        // Resuming (paused: false) clears the streak; redeliver starts a fresh run against the fixed URL.
        $fixed = $webhooks->update($owner, $tenant->publicId, $endpoint->publicId, $disabled->version, ['url' => WebhookReceiver::url('/ok')]);
        $resumed = $webhooks->update($owner, $tenant->publicId, $endpoint->publicId, $fixed->version, ['paused' => false]);
        self::assertSame(['active', 0, null], [$resumed->state, $resumed->failureStreak, $resumed->disabledReason]);
        $this->services->worker(['default'])->run(drain: true);
        self::assertSame('succeeded', $this->deliveryRow($second)['state'], 'What waited went out on resume.');
        $redelivered = $webhooks->redeliver($owner, $tenant->publicId, $endpoint->publicId, (string) $row['public_id']);
        self::assertSame(['pending', 0, $row['public_id'], 'evt_fail_1'], [$redelivered->state, $redelivered->attempt, $redelivered->redeliveryOf, $redelivered->eventId]);
        $this->services->worker(['default'])->run(drain: true);
        self::assertSame('succeeded', $this->deliveryRow($redelivered->id)['state']);
        self::assertSame('exhausted', $this->deliveryRow($deliveryId)['state'], 'The original stays as it ended.');
    }

    public function testStreakOfFiftyDisablesEndpoint(): void
    {
        $tenant = $this->tenant();
        $webhooks = $this->webhooks();
        $endpoint = $webhooks->create($this->owner($tenant), $tenant->publicId, ['url' => WebhookReceiver::url('/fail'), 'event_types' => ['*']])['endpoint'];
        for ($i = 1; $i <= WebhookService::DISABLE_AFTER_STREAK; $i++) {
            $id = $webhooks->createDelivery($this->endpointRow($endpoint->publicId), null, "evt_streak_$i", 'message.delivered', '{}', $this->clock->now());
            $webhooks->send($id);
            $this->clock->advance('PT1S');
        }
        $disabled = $this->endpointRow($endpoint->publicId);
        self::assertSame('disabled', $disabled->state);
        self::assertStringContainsString('50 consecutive', (string) $disabled->disabledReason);
        // A disabled endpoint receives no new deliveries from the outbox.
        $this->services->outbox()->publish($tenant->id, 'message.delivered', 'message', 'msg_00000000000000000000000000', []);
        $this->services->outboxDispatcher()->dispatchBatch();
        self::assertSame(50, (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries'));
    }

    public function testRedirectAndPauseAndRotation(): void
    {
        $tenant = $this->tenant();
        $owner = $this->owner($tenant);
        $webhooks = $this->webhooks();
        $created = $webhooks->create($owner, $tenant->publicId, ['url' => WebhookReceiver::url('/redirect'), 'event_types' => ['message.delivered']]);
        $endpoint = $created['endpoint'];
        $id = $webhooks->createDelivery($endpoint, null, 'evt_r', 'message.delivered', '{}', $this->clock->now());
        self::assertSame('pending', $webhooks->send($id));
        self::assertStringContainsString('redirect', (string) $this->deliveryRow($id)['error']);
        self::assertSame(302, (int) $this->deliveryRow($id)['response_status']);
        self::assertCount(1, WebhookReceiver::received(), 'The redirect is not followed.');

        $paused = $webhooks->update($owner, $tenant->publicId, $endpoint->publicId, $endpoint->version, ['paused' => true]);
        self::assertSame('paused', $paused->state);
        $this->services->outbox()->publish($tenant->id, 'message.delivered', 'message', 'msg_00000000000000000000000000', []);
        $this->services->outboxDispatcher()->dispatchBatch();
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries'), 'A paused endpoint gets no new deliveries.');
        $resumed = $webhooks->update($owner, $tenant->publicId, $endpoint->publicId, $paused->version, ['paused' => false]);
        $webhooks->update($owner, $tenant->publicId, $endpoint->publicId, $resumed->version, ['url' => WebhookReceiver::url('/ok')]);

        $old = $created['secret'];
        $new = $webhooks->rotateSecret($owner, $tenant->publicId, $endpoint->publicId)['secret'];
        self::assertNotSame($old, $new);
        self::assertSame([$new, $old], $webhooks->secretsFor($this->endpointRow($endpoint->publicId)));
        $this->clock->advance('PT1H');
        $this->db->update('webhook_deliveries', ['next_attempt_at' => $this->db->now()], ['id' => $id]);
        $this->services->worker(['default'])->run(drain: true);
        (new WebhookRetryTask($webhooks))->run($this->clock->now());
        $this->services->worker(['default'])->run(drain: true);
        self::assertSame('succeeded', $this->deliveryRow($id)['state']);
        $received = WebhookReceiver::received();
        $request = $received[array_key_last($received)];
        self::assertSame('/ok', $request['path']);
        $signature = (string) $request['headers']['mailkern-signature'];
        self::assertCount(2, explode(',', $signature));
        $timestamp = (string) $request['headers']['mailkern-timestamp'];
        self::assertTrue(WebhookSigner::verify($old, $timestamp, (string) $request['body'], $signature, 300, (int) $timestamp));
        self::assertTrue(WebhookSigner::verify($new, $timestamp, (string) $request['body'], $signature, 300, (int) $timestamp));
        $this->clock->advance('P2D');
        self::assertSame([$new], $webhooks->secretsFor($this->endpointRow($endpoint->publicId)), 'The overlap ended.');

        $test = $webhooks->test($owner, $tenant->publicId, $endpoint->publicId);
        self::assertSame(['succeeded', 'webhook.test', null], [$test->state, $test->eventType, $test->messageId]);
    }

    public function testValidationRefusesBadUrlsAndUnknownEvents(): void
    {
        $tenant = $this->tenant();
        $owner = $this->owner($tenant);
        $webhooks = $this->webhooks();
        $cases = [
            ['https://10.0.0.1/hook', ['*'], '/url', 'invalid_url'],
            ['https://169.254.169.254/latest/meta-data', ['*'], '/url', 'invalid_url'],
            ['https://[::ffff:192.168.1.1]/hook', ['*'], '/url', 'invalid_url'],
            ['https://[fd00::1]/hook', ['*'], '/url', 'invalid_url'],
            ['https://user:pass@203.0.113.10/hook', ['*'], '/url', 'invalid_url'],
            ['https://203.0.113.10/hook#part', ['*'], '/url', 'invalid_url'],
            ['ftp://203.0.113.10/hook', ['*'], '/url', 'invalid_url'],
            ['https://no-such-host.mailkern-test.example/hook', ['*'], '/url', 'invalid_url'],
            ['not a url', ['*'], '/url', 'format'],
            [WebhookReceiver::url('/ok'), ['message.exploded'], '/event_types/0', 'unknown_event'],
            [WebhookReceiver::url('/ok'), ['contact.*'], '/event_types/0', 'unknown_event'],
            [WebhookReceiver::url('/ok'), [], '/event_types', 'required'],
            [WebhookReceiver::url('/ok'), ['*', '*'], '/event_types', 'unique'],
        ];
        foreach ($cases as [$url, $types, $pointer, $code]) {
            try {
                $webhooks->create($owner, $tenant->publicId, ['url' => $url, 'event_types' => $types]);
                self::fail("Accepted $url " . json_encode($types));
            } catch (Failure $e) {
                self::assertSame(422, $e->status, $url);
                self::assertSame([$pointer, $code], [$e->extra['errors'][0]['pointer'], $e->extra['errors'][0]['code']], $url . ' ' . json_encode($e->extra));
            }
        }
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM webhook_endpoints'));
        // Production refuses http and this machine; the test environment lets its own receiver through.
        $production = new \Mailkern\Webhooks\SsrfGuard($this->services->dnsResolver(), $this->services->webhookHttp());
        foreach (['http://203.0.113.10/hook' => 'https', 'https://127.0.0.1/hook' => 'private or reserved', 'https://[::1]/hook' => 'private or reserved'] as $url => $why) {
            try {
                $production->validateUrl($url);
                self::fail("Production accepted $url");
            } catch (\Mailkern\Webhooks\SsrfException $e) {
                self::assertStringContainsString($why, $e->getMessage());
            }
        }
    }
}
