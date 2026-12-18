<?php

declare(strict_types=1);

namespace Mailkern\Webhooks;

use Mailkern\Kernel\Clock;
use Mailkern\Messages\MessageRepository;
use Mailkern\Shared\Outbox\OutboxSubscriber;
use Mailkern\Tenants\TenantRepository;

/**
 * Turns dispatched outbox events into pending deliveries for every endpoint of the event's tenant that takes
 * the type now (WebhookService::endpointsFor): an endpoint never receives another tenant's events. Idempotent
 * on (endpoint, event): a redelivered outbox event does not create a second delivery.
 *
 * Copied from HeySender (Integrations/Webhooks/WebhookOutboxSubscriber, commit 8e7b90f). Changes: the tenant
 * for the workspace; a message event's body carries the message (its recipient decrypted here, so the outbox
 * row never holds the address), and an event whose message was erased meanwhile is dropped.
 */
final class WebhookOutboxSubscriber implements OutboxSubscriber
{
    public function __construct(
        private readonly WebhookService $webhooks,
        private readonly MessageRepository $messages,
        private readonly TenantRepository $tenants,
        private readonly Clock $clock,
    ) {
    }

    public function subscribedTo(): array
    {
        return ['message.*'];
    }

    public function handle(array $event): void
    {
        $type = $event['event_type'];
        $endpoints = $this->webhooks->endpointsFor($event['tenant_id'], $type);
        if ($endpoints === []) {
            return;
        }
        $tenant = $this->tenants->byId($event['tenant_id']);
        if ($tenant === null) {
            return;
        }
        $data = ['object' => ['type' => $event['aggregate_type'], 'id' => $event['aggregate_id']]];
        if ($event['message_id'] !== null) {
            $message = $this->messages->byId($event['message_id']);
            if ($message === null || $message->tenantId !== $tenant->id) {
                return;
            }
            $data['message'] = [
                'id' => $message->publicId,
                'submission_id' => $message->submissionId,
                'from' => $message->fromEmail,
                'to' => $message->toEmail,
                'subject' => $message->subject,
                'tags' => (object) $message->tags,
            ];
        }
        $data += $event['payload'];
        $createdAt = (new \DateTimeImmutable($event['created_at'], new \DateTimeZone('UTC')))->format(DATE_ATOM);
        $body = WebhookSigner::body($event['event_id'], $type, $createdAt, $tenant->publicId, $data);
        foreach ($endpoints as $endpoint) {
            $deliveryId = $this->webhooks->createDelivery($endpoint, $event['message_id'], $event['event_id'], $type, $body, $this->clock->now());
            $this->webhooks->enqueueDelivery($deliveryId);
        }
    }
}
