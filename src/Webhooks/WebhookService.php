<?php

declare(strict_types=1);

namespace Mailkern\Webhooks;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Db\ListQuery;
use Mailkern\Db\Page;
use Mailkern\Deletion\ConfirmTokens;
use Mailkern\Deletion\DeletionPlan;
use Mailkern\Deletion\NotDeleted;
use Mailkern\Jobs\JobQueue;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\Notices\NoticeService;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Shared\Crypto\Encryptor;
use Mailkern\Shared\Outbox\Outbox;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * A tenant's webhook endpoints (R8) and their deliveries (R8a). Copied from HeySender (Integrations/Webhooks/
 * WebhookService, commit 8e7b90f) and adapted to Mailkern's resource contract (docs/PLAN.md section 4):
 * create, read, list, update with If-Match, soft delete, restore and hard delete with a confirmed preview,
 * plus rotate secret, send test event, and the deliveries: list, read, redeliver.
 *
 * Kept from HeySender: secrets envelope-encrypted, shown once, rotated with a 24-hour overlap in which both
 * sign; deliveries are rows with their own retry schedule (1, 5, 15, 60, 240 and 720 minutes, with jitter;
 * exhausted after 8 attempts), and the job queue only carries "send this delivery now"; an endpoint is
 * disabled after 50 failed deliveries in a row or three days of failing, and paused or disabled endpoints get
 * no new deliveries while their pending ones wait; at most 50 endpoints per tenant.
 *
 * Changed: the tenant for the workspace; scopes webhooks:read, webhooks:write and webhooks:delete for the
 * workspace permission; pause and resume are the update's "paused" field; HeySender's delete erased the
 * endpoint, here it is a soft delete (pending deliveries pause, restore resumes them) and erasing is the
 * hard delete, which cascades the deliveries (section 5). HeySender's replay reset a delivery; redeliver adds a
 * new delivery of the same event, so deliveries stay append-only. Disabling is audited; HeySender's in-app
 * notification has no counterpart in Mailkern yet. Delivery bodies are stored encrypted.
 */
final class WebhookService
{
    public const int MAX_ATTEMPTS = 8;
    public const int DISABLE_AFTER_STREAK = 50;
    public const int DISABLE_AFTER_SECONDS = 3 * 86400;
    public const int ROTATION_OVERLAP_SECONDS = 86400;
    public const int MAX_ENDPOINTS = 50;
    public const string JOB = 'webhook.deliver';
    /** Minutes between attempts, indexed by attempt number already made. */
    private const array BACKOFF_MINUTES = [1, 5, 15, 60, 240, 720];

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly WebhookEndpointRepository $endpoints,
        private readonly WebhookDeliveryRepository $deliveries,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
        private readonly ConfirmTokens $tokens,
        private readonly Encryptor $encryptor,
        private readonly JobQueue $jobs,
        private readonly SsrfGuard $guard,
        /** Work item #304: the owners are told when Mailkern disables an endpoint. */
        private readonly ?NoticeService $notices = null,
    ) {
    }

    // ---- endpoints -------------------------------------------------------------------------

    /**
     * @param array<string, mixed> $input
     * @return array{endpoint: WebhookEndpoint, secret: string}
     */
    public function create(Actor $actor, string $tenantPublicId, array $input): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::WEBHOOKS_WRITE);
        $clean = WebhookEndpointRules::forCreate($input);
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore it before adding webhook endpoints.');
        }
        $url = $this->validatedUrl($clean['url']);
        $secret = self::newSecret();
        $endpoint = $this->db->transaction(function () use ($actor, $tenant, $clean, $url, $secret): WebhookEndpoint {
            if ($this->endpoints->countLive($tenant->id) >= self::MAX_ENDPOINTS) {
                throw Failure::conflict('limit_reached', 'A tenant can have at most 50 webhook endpoints. Delete one you no longer use first.');
            }
            $created = $this->endpoints->create([
                'url' => $url,
                'description' => $clean['description'],
                'event_types' => json_encode($clean['event_types'], JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES),
                'secret_current_encrypted' => '',
                'state' => 'active',
                'failure_streak' => 0,
            ], $actor, $tenant->id);
            $this->endpoints->record($created->id, ['secret_current_encrypted' => $this->encryptor->encrypt($secret, self::context($created->publicId))]);
            $this->audit->record($actor, $tenant->id, 'webhook_endpoint.created', 'webhook_endpoint', $created->publicId, ['url' => $url, 'event_types' => $clean['event_types']]);
            return $this->endpoints->byId($created->id) ?? throw Failure::notFound('webhook endpoint');
        });
        return ['endpoint' => $endpoint, 'secret' => $secret];
    }

    public function get(Actor $actor, string $tenantPublicId, string $publicId): WebhookEndpoint
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::WEBHOOKS_READ);
        return $this->endpoints->find($publicId, $tenant->id) ?? throw Failure::notFound('webhook endpoint');
    }

    /** @return Page<WebhookEndpoint> */
    public function list(Actor $actor, string $tenantPublicId, ListQuery $query, ?string $state = null): Page
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::WEBHOOKS_READ);
        $filters = [];
        if ($state !== null) {
            if (!in_array($state, WebhookEndpoint::STATES, true)) {
                throw Failure::field('/delivery_state', 'enum', 'Delivery state must be one of: ' . implode(', ', WebhookEndpoint::STATES) . '.');
            }
            $filters['state'] = $state;
        }
        return $this->endpoints->list($query, $tenant->id, $filters);
    }

    /** @param array<string, mixed> $input */
    public function update(Actor $actor, string $tenantPublicId, string $publicId, ?int $version, array $input): WebhookEndpoint
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::WEBHOOKS_WRITE);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag) so a concurrent change is not overwritten.');
        }
        $clean = WebhookEndpointRules::forUpdate($input);
        $url = isset($clean['url']) ? $this->validatedUrl($clean['url']) : null;
        $result = $this->db->transaction(function () use ($actor, $tenant, $publicId, $version, $clean, $url): array {
            $found = $this->endpoints->find($publicId, $tenant->id) ?? throw Failure::notFound('webhook endpoint');
            $current = $this->endpoints->lock($found->id) ?? throw Failure::notFound('webhook endpoint');
            if ($current->isDeleted()) {
                throw Failure::conflict('deleted', 'This webhook endpoint is deleted. Restore it before editing it.');
            }
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The webhook endpoint changed since version $version; it is at version {$current->version}. Load it again.");
            }
            $set = [];
            $detail = [];
            if ($url !== null && $url !== $current->url) {
                $set['url'] = $url;
                $detail['url'] = ['from' => $current->url, 'to' => $url];
            }
            if (isset($clean['description']) && $clean['description'] !== $current->description) {
                $set['description'] = $clean['description'];
                $detail['description_changed'] = true;
            }
            if (isset($clean['event_types']) && $clean['event_types'] !== $current->eventTypes) {
                $set['event_types'] = json_encode($clean['event_types'], JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES);
                $detail['event_types'] = ['from' => $current->eventTypes, 'to' => $clean['event_types']];
            }
            $resumed = false;
            if (isset($clean['paused'])) {
                if ($clean['paused'] && $current->state !== 'paused') {
                    $set['state'] = 'paused';
                    $detail['state'] = ['from' => $current->state, 'to' => 'paused'];
                } elseif (!$clean['paused'] && $current->state !== 'active') {
                    // Resume starts fresh: the streak and the reason go, and what waited is due now.
                    $set += ['state' => 'active', 'disabled_reason' => null, 'failure_streak' => 0, 'failing_since' => null];
                    $detail['state'] = ['from' => $current->state, 'to' => 'active'];
                    $resumed = true;
                }
            }
            if ($set === []) {
                return ['endpoint' => $current, 'resume' => []];
            }
            $this->endpoints->update($current->id, $version, $set) || throw Failure::preconditionFailed('The webhook endpoint changed while you saved. Load it again.');
            // A pause or a resume on its own is its own action in the log (QA "looked odd" list), not an edit.
            $action = array_keys($detail) === ['state']
                ? ($detail['state']['to'] === 'paused' ? 'webhook_endpoint.paused' : 'webhook_endpoint.resumed')
                : 'webhook_endpoint.updated';
            $this->audit->record($actor, $tenant->id, $action, 'webhook_endpoint', $current->publicId, $detail);
            if ($resumed) {
                $this->notices?->resolve($tenant->id, 'webhook_endpoint', $current->publicId, 'Resumed by ' . $actor->labelIn($tenant->id));
            }
            return [
                'endpoint' => $this->endpoints->byId($current->id) ?? throw Failure::notFound('webhook endpoint'),
                'resume' => $resumed && !$tenant->isInactive() ? $this->deliveries->resume($current->id) : [],
            ];
        });
        foreach ($result['resume'] as $deliveryId) {
            $this->enqueueDelivery($deliveryId);
        }
        return $result['endpoint'];
    }

    /** Soft delete: no new deliveries, and the pending ones wait until the endpoint is restored. */
    public function delete(Actor $actor, string $tenantPublicId, string $publicId): WebhookEndpoint
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::WEBHOOKS_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): WebhookEndpoint {
            $endpoint = $this->endpoints->find($publicId, $tenant->id) ?? throw Failure::notFound('webhook endpoint');
            if ($endpoint->isDeleted()) {
                return $endpoint;
            }
            $this->endpoints->softDelete($endpoint->id, $actor);
            $this->audit->record($actor, $tenant->id, 'webhook_endpoint.deleted', 'webhook_endpoint', $endpoint->publicId, ['url' => $endpoint->url, 'pending_deliveries' => $endpoint->deliveries['pending']]);
            $this->notices?->resolve($tenant->id, 'webhook_endpoint', $endpoint->publicId, 'Endpoint deleted by ' . $actor->labelIn($tenant->id));
            return $this->endpoints->byId($endpoint->id) ?? throw Failure::notFound('webhook endpoint');
        });
    }

    /** Bring the endpoint back as it was; its pending deliveries are due again at once. */
    public function restore(Actor $actor, string $tenantPublicId, string $publicId): WebhookEndpoint
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::WEBHOOKS_DELETE);
        $result = $this->db->transaction(function () use ($actor, $tenant, $publicId): array {
            $found = $this->endpoints->find($publicId, $tenant->id) ?? throw Failure::notFound('webhook endpoint');
            $endpoint = $this->endpoints->lock($found->id) ?? throw Failure::notFound('webhook endpoint');
            if (!$endpoint->isDeleted()) {
                throw Failure::conflict('not_deleted', 'This webhook endpoint is not deleted.');
            }
            if ($tenant->isInactive()) {
                throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore the tenant first.');
            }
            $this->endpoints->restore($endpoint->id);
            $resumed = $endpoint->state === 'active' ? $this->deliveries->resume($endpoint->id) : [];
            $this->audit->record($actor, $tenant->id, 'webhook_endpoint.restored', 'webhook_endpoint', $endpoint->publicId, ['url' => $endpoint->url, 'resumed_deliveries' => count($resumed)]);
            return ['endpoint' => $this->endpoints->byId($endpoint->id) ?? throw Failure::notFound('webhook endpoint'), 'resume' => $resumed];
        });
        foreach ($result['resume'] as $deliveryId) {
            $this->enqueueDelivery($deliveryId);
        }
        return $result['endpoint'];
    }

    /** @return array<string, mixed> */
    public function previewHardDelete(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::WEBHOOKS_DELETE);
        $endpoint = $this->endpoints->find($publicId, $tenant->id) ?? throw Failure::notFound('webhook endpoint');
        NotDeleted::refuse($endpoint->isDeleted(), 'webhook endpoint');
        $plan = $this->plan($endpoint);
        return $plan->toApi() + $this->tokens->issue($actor, $plan);
    }

    public function hardDelete(Actor $actor, string $tenantPublicId, string $publicId, ?string $token): void
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::WEBHOOKS_DELETE);
        $this->db->transaction(function () use ($actor, $tenant, $publicId, $token): void {
            $found = $this->endpoints->find($publicId, $tenant->id) ?? throw Failure::notFound('webhook endpoint');
            $endpoint = $this->endpoints->lock($found->id) ?? throw Failure::notFound('webhook endpoint');
            NotDeleted::refuse($endpoint->isDeleted(), 'webhook endpoint');
            $plan = $this->plan($endpoint);
            $this->tokens->consume($token, $actor, $plan);
            $this->endpoints->hardDelete($endpoint->id);
            $this->audit->record($actor, $tenant->id, 'webhook_endpoint.erased', 'webhook_endpoint', $endpoint->publicId, ['url' => $endpoint->url] + $plan->toApi());
        });
    }

    /** Erasing the endpoint erases its secrets and every delivery to it (section 5: cascade). */
    public function plan(WebhookEndpoint $endpoint): DeletionPlan
    {
        $counts = $this->deliveries->countsOfEndpoint($endpoint->id);
        $pending = $counts['pending'] > 0 ? " ({$counts['pending']} still pending, which are then never sent)" : '';
        return (new DeletionPlan('webhook_endpoint', $endpoint->publicId, $endpoint->name()))
            ->cascade('webhook_delivery', $counts['all'], "Every delivery to this endpoint with the body sent$pending")
            ->cascade('signing_secret', 1, 'The signing secret: a receiver still holding it verifies nothing Mailkern sends any more');
    }

    /**
     * Issue a new secret; the old one keeps signing for 24 hours, so the receiver can switch without missing a
     * delivery. Returns the new secret, shown once.
     *
     * @return array{endpoint: WebhookEndpoint, secret: string}
     */
    public function rotateSecret(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::WEBHOOKS_WRITE);
        $secret = self::newSecret();
        $endpoint = $this->db->transaction(function () use ($actor, $tenant, $publicId, $secret): WebhookEndpoint {
            $found = $this->endpoints->find($publicId, $tenant->id) ?? throw Failure::notFound('webhook endpoint');
            $endpoint = $this->endpoints->lock($found->id) ?? throw Failure::notFound('webhook endpoint');
            if ($endpoint->isDeleted()) {
                throw Failure::conflict('deleted', 'This webhook endpoint is deleted. Restore it before rotating its secret.');
            }
            $this->endpoints->update($endpoint->id, $endpoint->version, [
                'secret_previous_encrypted' => $endpoint->secretCurrentEncrypted,
                'secret_current_encrypted' => $this->encryptor->encrypt($secret, self::context($endpoint->publicId)),
                'secret_rotated_at' => $this->db->now(),
            ]) || throw Failure::preconditionFailed('The webhook endpoint changed while you rotated its secret. Try again.');
            $this->audit->record($actor, $tenant->id, 'webhook_endpoint.secret_rotated', 'webhook_endpoint', $endpoint->publicId, ['overlap_seconds' => self::ROTATION_OVERLAP_SECONDS]);
            return $this->endpoints->byId($endpoint->id) ?? throw Failure::notFound('webhook endpoint');
        });
        return ['endpoint' => $endpoint, 'secret' => $secret];
    }

    /** Send a webhook.test event right now, whatever the endpoint's state, and return the delivery. */
    public function test(Actor $actor, string $tenantPublicId, string $publicId): WebhookDelivery
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::WEBHOOKS_WRITE);
        $endpoint = $this->endpoints->find($publicId, $tenant->id) ?? throw Failure::notFound('webhook endpoint');
        if ($endpoint->isDeleted()) {
            throw Failure::conflict('deleted', 'This webhook endpoint is deleted. Restore it before testing it.');
        }
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore the tenant first.');
        }
        $eventId = Ids::make(Outbox::PREFIX, $this->clock->now());
        $body = WebhookSigner::body($eventId, WebhookEvents::TEST, $this->clock->now()->format(DATE_ATOM), $tenant->publicId, [
            'object' => ['type' => 'webhook_endpoint', 'id' => $endpoint->publicId],
            'message' => 'This is a test delivery from Mailkern.',
            'sent_by' => $actor->labelIn($tenant->id),
        ]);
        $deliveryId = $this->deliveries->add($endpoint, null, $eventId, WebhookEvents::TEST, $body, $this->clock->now(), $actor->labelIn($tenant->id));
        $this->send($deliveryId);
        $this->audit->record($actor, $tenant->id, 'webhook_endpoint.tested', 'webhook_endpoint', $endpoint->publicId, ['delivery' => (string) $this->db->value('SELECT public_id FROM webhook_deliveries WHERE id = ?', [$deliveryId])]);
        return $this->deliveries->byId($deliveryId) ?? throw Failure::notFound('webhook delivery');
    }

    // ---- deliveries (read, list, redeliver) ------------------------------------------------

    /** @return Page<WebhookDelivery> */
    public function deliveries(Actor $actor, string $tenantPublicId, string $endpointPublicId, int $limit, ?string $cursor, ?string $state, ?string $eventType, ?string $search = null): Page
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::WEBHOOKS_READ);
        $endpoint = $this->endpoints->find($endpointPublicId, $tenant->id) ?? throw Failure::notFound('webhook endpoint');
        if ($state !== null && !in_array($state, WebhookDelivery::STATES, true)) {
            throw Failure::field('/state', 'enum', 'State must be one of: ' . implode(', ', WebhookDelivery::STATES) . '.');
        }
        if ($eventType !== null && !in_array($eventType, WebhookEvents::all(), true)) {
            throw Failure::field('/event_type', 'enum', 'Event type must be one of the catalog: ' . implode(', ', WebhookEvents::all()) . '.');
        }
        return $this->deliveries->list($tenant->id, $endpoint->id, $limit, $cursor, $state, $eventType, $search === '' ? null : $search);
    }

    public function delivery(Actor $actor, string $tenantPublicId, string $endpointPublicId, string $deliveryPublicId): WebhookDelivery
    {
        return $this->findDelivery($this->tenant($actor, $tenantPublicId, Scope::WEBHOOKS_READ), $endpointPublicId, $deliveryPublicId);
    }

    private function findDelivery(Tenant $tenant, string $endpointPublicId, string $deliveryPublicId): WebhookDelivery
    {
        $endpoint = $this->endpoints->find($endpointPublicId, $tenant->id) ?? throw Failure::notFound('webhook endpoint');
        $delivery = $this->deliveries->find($deliveryPublicId, $tenant->id);
        if ($delivery === null || $delivery->endpointId !== $endpoint->id) {
            throw Failure::notFound('webhook delivery');
        }
        return $delivery;
    }

    /**
     * Send a finished delivery's event again, as a new delivery with a fresh run of attempts: same event id
     * and body, so a receiver that dedupes on the event id recognises it. The original stays as it ended.
     */
    public function redeliver(Actor $actor, string $tenantPublicId, string $endpointPublicId, string $deliveryPublicId): WebhookDelivery
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::WEBHOOKS_WRITE);
        $original = $this->findDelivery($tenant, $endpointPublicId, $deliveryPublicId);
        $endpoint = $this->endpoints->byId($original->endpointId) ?? throw Failure::notFound('webhook endpoint');
        if ($endpoint->isDeleted()) {
            throw Failure::conflict('deleted', 'This webhook endpoint is deleted. Restore it before redelivering.');
        }
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore the tenant first.');
        }
        if ($original->state === 'pending') {
            throw Failure::conflict('not_redeliverable', 'This delivery is still being tried. Wait until it succeeded or was exhausted, then redeliver it.');
        }
        $body = $original->requestBody ?? throw Failure::conflict('not_redeliverable', 'The body of this delivery cannot be read any more (the encryption key changed).');
        $id = $this->db->transaction(function () use ($actor, $tenant, $endpoint, $original, $body): int {
            $id = $this->deliveries->add($endpoint, $original->messageId, $original->eventId, $original->eventType, $body, $this->clock->now(), $actor->labelIn($tenant->id), $original->publicId);
            $new = (string) $this->db->value('SELECT public_id FROM webhook_deliveries WHERE id = ?', [$id]);
            $this->audit->record($actor, $tenant->id, 'webhook_delivery.redelivered', 'webhook_delivery', $original->publicId, ['endpoint' => $endpoint->publicId, 'event_id' => $original->eventId, 'new_delivery' => $new]);
            return $id;
        });
        $this->enqueueDelivery($id);
        return $this->deliveries->byId($id) ?? throw Failure::notFound('webhook delivery');
    }

    // ---- the delivery machinery (outbox subscriber, job, retry task) -----------------------

    /** Record a pending delivery of an event. Idempotent on (endpoint, event). */
    public function createDelivery(WebhookEndpoint $endpoint, ?int $messageId, string $eventId, string $eventType, string $body, \DateTimeImmutable $nextAttemptAt): int
    {
        return $this->deliveries->add($endpoint, $messageId, $eventId, $eventType, $body, $nextAttemptAt, 'Mailkern');
    }

    public function enqueueDelivery(int $deliveryId): string
    {
        $row = $this->db->row('SELECT public_id, tenant_id FROM webhook_deliveries WHERE id = ?', [$deliveryId]) ?? throw new \RuntimeException("Delivery $deliveryId does not exist.");
        return $this->jobs->enqueue(self::JOB, ['delivery_id' => $deliveryId], ['lane' => 'default', 'unique_key' => 'webhook:' . $row['public_id'], 'max_attempts' => 1, 'tenant_id' => (int) $row['tenant_id']]);
    }

    /**
     * Perform one attempt for a delivery and record the outcome. Returns the new state. Safe to call twice: a
     * delivery that already succeeded or is exhausted is left alone. While the endpoint is deleted, paused or
     * disabled (a test event excepted) or the tenant is deleted, the delivery waits, pending, without an
     * attempt.
     */
    public function send(int $deliveryId): string
    {
        $delivery = $this->deliveries->byId($deliveryId) ?? throw new \RuntimeException("Delivery $deliveryId does not exist.");
        if ($delivery->state !== 'pending') {
            return $delivery->state;
        }
        $endpoint = $this->endpoints->byId($delivery->endpointId) ?? throw new \RuntimeException("The endpoint of delivery $deliveryId does not exist.");
        $tenant = $this->tenants->byId($endpoint->tenantId);
        $wait = match (true) {
            $tenant === null || $tenant->isInactive() => 'The tenant is deleted; this delivery waits until it is restored.',
            $endpoint->isDeleted() => 'The endpoint is deleted; this delivery waits until it is restored.',
            $endpoint->state !== 'active' && $delivery->eventType !== WebhookEvents::TEST => "The endpoint is {$endpoint->state}; this delivery waits until it is resumed.",
            default => null,
        };
        if ($wait !== null) {
            $this->deliveries->recordAttempt($deliveryId, ['error' => $wait], null);
            return 'pending';
        }
        $attempt = $delivery->attempt + 1;
        $now = $this->db->now();
        $body = $delivery->requestBody;
        if ($body === null) {
            $error = 'The body of this delivery cannot be read any more (the encryption key changed).';
            $this->deliveries->recordAttempt($deliveryId, ['state' => 'exhausted', 'attempt' => $attempt, 'error' => $error], ['attempt' => $attempt, 'at' => $now, 'status' => null, 'latency_ms' => null, 'error' => $error]);
            return 'exhausted';
        }
        $timestamp = $this->clock->now()->getTimestamp();
        $headers = WebhookSigner::headers($delivery->eventId, $delivery->eventType, $timestamp, $body, $this->secretsFor($endpoint));
        try {
            $result = $this->guard->post($endpoint->url, $headers, $body);
            $status = $result['status'];
            $latency = $result['latency_ms'];
            $excerpt = mb_substr(mb_scrub($result['body'], 'UTF-8'), 0, 1000);
            if ($status >= 200 && $status < 300) {
                $this->deliveries->recordAttempt($deliveryId, [
                    'state' => 'succeeded', 'attempt' => $attempt, 'response_status' => $status, 'response_excerpt' => $excerpt,
                    'latency_ms' => $latency, 'error' => null, 'delivered_at' => $now,
                ], ['attempt' => $attempt, 'at' => $now, 'status' => $status, 'latency_ms' => $latency, 'error' => null]);
                $this->endpoints->record($endpoint->id, ['failure_streak' => 0, 'failing_since' => null, 'last_success_at' => $now]);
                return 'succeeded';
            }
            $error = "The endpoint answered $status.";
        } catch (SsrfException $e) {
            $status = $e->status;
            $latency = $e->latencyMs;
            $excerpt = null;
            $error = $e->getMessage();
        }
        $exhausted = $attempt >= self::MAX_ATTEMPTS;
        $this->deliveries->recordAttempt($deliveryId, [
            'state' => $exhausted ? 'exhausted' : 'pending',
            'attempt' => $attempt,
            'response_status' => $status,
            'response_excerpt' => $excerpt,
            'latency_ms' => $latency,
            'error' => mb_substr($error, 0, 500),
            'next_attempt_at' => $this->db->format($exhausted ? $this->clock->now() : $this->nextAttempt($attempt)),
        ], ['attempt' => $attempt, 'at' => $now, 'status' => $status, 'latency_ms' => $latency, 'error' => mb_substr($error, 0, 500)]);
        $this->recordEndpointFailure($endpoint, $error);
        return $exhausted ? 'exhausted' : 'pending';
    }

    /** @return list<int> pending deliveries that are due, of endpoints that deliver */
    public function dueDeliveryIds(int $limit = 500): array
    {
        return $this->deliveries->dueIds($limit);
    }

    /**
     * The tenant's endpoints that take an event of this type now: active, not deleted, of a live tenant.
     *
     * @return list<WebhookEndpoint>
     */
    public function endpointsFor(int $tenantId, string $eventType): array
    {
        return array_values(array_filter($this->endpoints->delivering($tenantId), static fn (WebhookEndpoint $e): bool => WebhookEvents::matches($e->eventTypes, $eventType)));
    }

    /** @return list<string> current first, then the previous one during the rotation overlap */
    public function secretsFor(WebhookEndpoint $endpoint): array
    {
        $context = self::context($endpoint->publicId);
        $secrets = [$this->encryptor->decrypt($endpoint->secretCurrentEncrypted, $context)];
        if ($endpoint->secretPreviousEncrypted !== null && $endpoint->secretRotatedAt !== null) {
            $rotated = new \DateTimeImmutable($endpoint->secretRotatedAt, new \DateTimeZone('UTC'));
            if ($this->clock->now()->getTimestamp() - $rotated->getTimestamp() < self::ROTATION_OVERLAP_SECONDS) {
                try {
                    $secrets[] = $this->encryptor->decrypt($endpoint->secretPreviousEncrypted, $context);
                } catch (CryptoException) {
                    // The previous secret only eases a switch; the current one signs regardless.
                }
            }
        }
        return $secrets;
    }

    private function nextAttempt(int $attemptsMade): \DateTimeImmutable
    {
        $minutes = self::BACKOFF_MINUTES[min($attemptsMade, count(self::BACKOFF_MINUTES)) - 1];
        $seconds = $minutes * 60 + random_int(0, min(60, $minutes * 6));
        return $this->clock->now()->modify("+{$seconds} seconds");
    }

    private function recordEndpointFailure(WebhookEndpoint $endpoint, string $error): void
    {
        $now = $this->clock->now();
        $streak = $endpoint->failureStreak + 1;
        $failingSince = $endpoint->failingSince !== null ? new \DateTimeImmutable($endpoint->failingSince, new \DateTimeZone('UTC')) : $now;
        $set = ['failure_streak' => $streak, 'failing_since' => $this->db->format($failingSince), 'last_failure_at' => $this->db->format($now)];
        $continuous = $now->getTimestamp() - $failingSince->getTimestamp();
        if ($endpoint->state === 'active' && ($streak >= self::DISABLE_AFTER_STREAK || $continuous >= self::DISABLE_AFTER_SECONDS)) {
            $reason = $streak >= self::DISABLE_AFTER_STREAK
                ? "Disabled after $streak consecutive failed deliveries. Last error: " . mb_substr($error, 0, 120)
                : 'Disabled after three days of continuous failures. Last error: ' . mb_substr($error, 0, 120);
            $set['state'] = 'disabled';
            $set['disabled_reason'] = mb_substr($reason, 0, 255);
            $this->audit->record(Actor::system(), $endpoint->tenantId, 'webhook_endpoint.disabled', 'webhook_endpoint', $endpoint->publicId, ['reason' => $set['disabled_reason'], 'failure_streak' => $streak]);
        }
        $this->endpoints->record($endpoint->id, $set);
        if (($set['state'] ?? null) === 'disabled') {
            // Work item #304: an in-app notice for the owners, and an e-mail when the tenant's sending is set up.
            $this->notices?->endpointDisabled($endpoint, (string) $set['disabled_reason']);
        }
    }

    private function validatedUrl(string $url): string
    {
        try {
            return $this->guard->validateUrl($url)['url'];
        } catch (SsrfException $e) {
            throw Failure::field('/url', 'invalid_url', $e->getMessage());
        }
    }

    /** A new signing secret: "whsec_" and 48 hex characters (192 random bits). */
    private static function newSecret(): string
    {
        return 'whsec_' . bin2hex(random_bytes(24));
    }

    /** The encryption context of an endpoint's secrets: a ciphertext copied onto another row does not decrypt. */
    private static function context(string $endpointPublicId): string
    {
        return 'webhook:' . $endpointPublicId;
    }

    /** The tenant in the path, if the actor reaches it (404 otherwise), and the scope there (403). */
    private function tenant(Actor $actor, string $tenantPublicId, string $scope): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        return $tenant;
    }
}
