<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Retention\RetentionPurge;
use Mailkern\Retention\RetentionPurgeHandler;
use Mailkern\Retention\RetentionPurgeTask;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * Retention (slice 13; docs/PLAN.md, section 9, and decision 10): bodies past their retention lose their MIME
 * and the ledger stays; ledger rows past the tenant's setting go, with webhook deliveries (#303), outbox
 * events, raw provider events and usage marks; nothing in flight is touched; a run is bounded and idempotent;
 * each purge is one audit event with counts and no content.
 */
final class RetentionTest extends AppTestCase
{
    use SendingFixtures;

    private Tenant $tenant;
    private Actor $owner;
    private int $sent = 0;

    protected function setUp(): void
    {
        parent::setUp();
        $this->tenant = $this->tenant('Acme');
        $this->owner = $this->actorFor($this->member($this->tenant, 'owner', 'owner@example.com'));
        $this->readyToSend($this->tenant);
    }

    public function testBodiesArePurgedAndTheLedgerStays(): void
    {
        $sent = $this->sendAccepted('mailkern-reader@example.org');
        $scheduled = $this->sendAs($this->owner, $this->tenant, ['to' => ['mailkern-later@example.org'], 'scheduled_at' => '2026-12-20T09:00:00Z'])['messages'][0]->publicId;
        $this->outboxDispatched();
        $ledger = $this->ledgerOf($sent);

        $this->clock->advance('P3DT1H');
        $counts = $this->services->retentionPurge()->purgeTenant($this->tenantNow());

        self::assertSame(1, $counts['message_bodies_emptied']);
        self::assertSame(0, $counts['messages']);
        $body = $this->bodyOf($sent);
        self::assertSame('', $body['mime_encrypted'], 'the MIME is gone');
        self::assertSame($this->db->now(), $body['purged_at'], 'when it was purged');
        self::assertSame($ledger, $this->ledgerOf($sent), 'the message, its attempts and its events stay');
        self::assertSame('accepted', $this->messageRow($sent)['state']);
        self::assertNotSame('', $this->bodyOf($scheduled)['mime_encrypted'], 'a scheduled message keeps its body');
        self::assertNull($this->bodyOf($scheduled)['purged_at']);

        $event = $this->db->row("SELECT actor_label, tenant_id, target_public_id, detail FROM audit_events WHERE action = 'tenant.retention_purged'");
        self::assertNotNull($event);
        self::assertSame(['system', $this->tenant->id, $this->tenant->publicId], [$event['actor_label'], (int) $event['tenant_id'], $event['target_public_id']]);
        $detail = json_decode((string) $event['detail'], true);
        self::assertSame([1, 3, 30], [$detail['message_bodies_emptied'], $detail['message_bodies_days'], $detail['ledger_days']]);
        foreach (['mailkern-reader', 'news@', 'Hello', 'Hi there'] as $content) {
            self::assertStringNotContainsString($content, (string) $event['detail'], 'counts, never content');
        }

        // Idempotent: a second run finds nothing and records nothing.
        self::assertSame(0, array_sum($this->services->retentionPurge()->purgeTenant($this->tenantNow())));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'tenant.retention_purged'"));
    }

    public function testLedgerRowsOlderThanTheTenantsSettingArePurged(): void
    {
        $this->setRetention($this->tenant, ['message_bodies_days' => 2, 'ledger_days' => 7]);
        $old = $this->sendAccepted('mailkern-old@example.org');
        $scheduled = $this->sendAs($this->owner, $this->tenant, ['to' => ['mailkern-scheduled@example.org'], 'scheduled_at' => '2026-12-30T09:00:00Z'])['messages'][0]->publicId;
        $awaiting = $this->sendAccepted('mailkern-awaiting@example.org');
        $this->outboxDispatched();
        $endpoint = $this->endpoint();
        $this->delivery($endpoint, $this->messageId($awaiting), 'pending');
        $this->delivery($endpoint, $this->messageId($old), 'succeeded');
        $this->delivery($endpoint, null, 'exhausted');
        $this->rawEvent('processed');
        $this->rawEvent('received');
        $oldLedger = $this->ledgerOf($old);
        self::assertGreaterThan(0, $oldLedger['attempts']);

        $this->clock->advance('P8D');
        $recent = $this->sendAccepted('mailkern-recent@example.org');
        $this->outboxDispatched();
        $counts = $this->services->retentionPurge()->purgeTenant($this->tenantNow());

        self::assertNull($this->db->row('SELECT id FROM messages WHERE public_id = ?', [$old]), 'past the ledger: gone');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM delivery_attempts WHERE message_id = ?', [$oldLedger['id']]));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM delivery_events WHERE message_id = ?', [$oldLedger['id']]));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM message_bodies WHERE id = ?', [$oldLedger['body_id']]), 'its body went with it');
        self::assertSame('queued', $this->messageRow($scheduled)['state'], 'in flight: kept');
        self::assertNotSame('', $this->bodyOf($scheduled)['mime_encrypted']);
        self::assertSame('accepted', $this->messageRow($awaiting)['state'], 'a pending webhook delivery keeps its message');
        self::assertSame('accepted', $this->messageRow($recent)['state'], 'younger than the setting: kept');
        self::assertSame(['pending'], array_column($this->db->rows('SELECT state FROM webhook_deliveries ORDER BY id'), 'state'), 'finished deliveries went (#303)');
        self::assertSame(['received'], array_column($this->db->rows('SELECT state FROM provider_raw_events'), 'state'), 'an unprocessed raw event stays');
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM outbox_events WHERE message_id IS NULL OR message_id = ?", [$oldLedger['id']]));
        self::assertGreaterThan(0, (int) $this->db->value('SELECT COUNT(*) FROM usage_daily WHERE tenant_id = ?', [$this->tenant->id]), 'daily usage counts stay');

        self::assertSame(1, $counts['messages']);
        self::assertSame($oldLedger['attempts'], $counts['delivery_attempts']);
        self::assertSame($oldLedger['events'], $counts['delivery_events']);
        self::assertSame(2, $counts['webhook_deliveries'], 'one with its message, one of its own');
        self::assertSame(1, $counts['raw_events']);
        self::assertSame(1, $counts['message_bodies']);
        self::assertGreaterThan(0, $counts['usage_marks']);
        // The recent body is younger than 2 days; the awaiting one is past 2 days and emptied, its ledger kept.
        self::assertSame('', $this->bodyOf($awaiting)['mime_encrypted']);
        self::assertNotSame('', $this->bodyOf($recent)['mime_encrypted']);
    }

    public function testAPurgeIsBoundedAndGoesOnInTheNextRun(): void
    {
        $this->setRetention($this->tenant, ['message_bodies_days' => 1, 'ledger_days' => 1]);
        $this->sendAccepted('mailkern-one@example.org');
        $this->outboxDispatched();
        $body = (int) $this->db->value('SELECT body_id FROM messages LIMIT 1');
        // Many usage marks, more than one run may erase.
        $limit = RetentionPurge::BATCH * RetentionPurge::MAX_BATCHES;
        $this->db->execute(
            'INSERT INTO usage_subjects (tenant_id, metric, subject_type, subject_id, day, quantity, created_at) SELECT ?, ?, ?, CONCAT(?, seq), ?, 1, ? FROM seq_1_to_' . ($limit + 10),
            [$this->tenant->id, 'mailkern_test', 'message', 'mailkern-', '2026-12-03', $this->db->now()],
        );
        $this->clock->advance('P2D');

        $first = $this->services->retentionPurge()->purgeTenant($this->tenantNow());
        self::assertSame($limit, $first['usage_marks'], 'one run stops after its batches');
        $second = $this->services->retentionPurge()->purgeTenant($this->tenantNow());
        self::assertGreaterThan(0, $second['usage_marks'], 'the rest goes in the next run');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM usage_subjects WHERE tenant_id = ?', [$this->tenant->id]));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM message_bodies WHERE id = ?', [$body]));
    }

    public function testTheWorkerRunsThePurgeEveryHour(): void
    {
        $this->sendAccepted('mailkern-reader@example.org');
        $this->outboxDispatched();
        $this->clock->advance('P4D');
        $task = new RetentionPurgeTask($this->services->queue());
        self::assertSame([RetentionPurgeHandler::TYPE, 3600], [$task->name(), $task->intervalSeconds()]);
        $task->run($this->clock->now());
        $task->run($this->clock->now());
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM jobs WHERE type = ? AND state = 'queued'", [RetentionPurgeHandler::TYPE]), 'one purge at a time');
        $this->services->worker(['default'])->run(drain: true);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'tenant.retention_purged' AND tenant_id = ?", [$this->tenant->id]));
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM message_bodies WHERE purged_at IS NOT NULL'));
    }

    private function sendAccepted(string $to): string
    {
        $this->tick();
        $id = $this->sendAs($this->owner, $this->tenant, ['to' => [$to]])['messages'][0]->publicId;
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(++$this->sent));
        $this->runDelivery();
        self::assertSame('accepted', $this->messageRow($id)['state']);
        return $id;
    }

    /** The outbox has handed every event on: nothing is pending (webhooks are tested with their own rows). */
    private function outboxDispatched(): void
    {
        $this->db->execute("UPDATE outbox_events SET state = 'dispatched', dispatched_at = ? WHERE state = 'pending'", [$this->db->now()]);
    }

    /** @param array<string, ?int> $retention */
    private function setRetention(Tenant $tenant, array $retention): void
    {
        $current = $this->services->tenantRepository()->byId($tenant->id);
        self::assertNotNull($current);
        $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, $current->version, ['retention' => $retention]);
    }

    private function tenantNow(): Tenant
    {
        return $this->services->tenantRepository()->byId($this->tenant->id) ?? throw new \LogicException('no tenant');
    }

    /** @return array{id: int, body_id: int, attempts: int, events: int} */
    private function ledgerOf(string $publicId): array
    {
        $row = $this->messageRow($publicId);
        return [
            'id' => (int) $row['id'],
            'body_id' => (int) $row['body_id'],
            'attempts' => (int) $this->db->value('SELECT COUNT(*) FROM delivery_attempts WHERE message_id = ?', [$row['id']]),
            'events' => (int) $this->db->value('SELECT COUNT(*) FROM delivery_events WHERE message_id = ?', [$row['id']]),
        ];
    }

    /** @return array<string, mixed> */
    private function bodyOf(string $messagePublicId): array
    {
        return (array) $this->db->row('SELECT b.mime_encrypted, b.purged_at FROM message_bodies b JOIN messages m ON m.body_id = b.id WHERE m.public_id = ?', [$messagePublicId]);
    }

    private function endpoint(): int
    {
        $now = $this->db->now();
        return $this->db->insert('webhook_endpoints', [
            'public_id' => 'whe_' . strtoupper(bin2hex(random_bytes(13))), 'tenant_id' => $this->tenant->id, 'url' => 'https://hooks.example.org/mailkern-test',
            'event_types' => '["message.accepted"]', 'secret_current_encrypted' => 'x', 'created_at' => $now, 'created_by_type' => 'system', 'created_by_label' => 'system', 'updated_at' => $now,
        ]);
    }

    private function delivery(int $endpoint, ?int $messageId, string $state): void
    {
        $now = $this->db->now();
        $this->db->insert('webhook_deliveries', [
            'public_id' => 'whd_' . strtoupper(bin2hex(random_bytes(13))), 'tenant_id' => $this->tenant->id, 'endpoint_id' => $endpoint, 'message_id' => $messageId,
            'event_id' => 'evt_' . strtoupper(bin2hex(random_bytes(13))), 'event_type' => 'message.accepted', 'state' => $state, 'request_body_encrypted' => 'x',
            'next_attempt_at' => $now, 'created_at' => $now, 'created_by_label' => 'system', 'updated_at' => $now,
        ]);
    }

    private function rawEvent(string $state): void
    {
        $this->db->insert('provider_raw_events', [
            'public_id' => 'raw_' . strtoupper(bin2hex(random_bytes(13))), 'tenant_id' => $this->tenant->id, 'checksum' => hash('sha256', random_bytes(8)),
            'sns_message_id' => 'mailkern-test', 'sns_type' => 'Notification', 'topic_arn' => 'arn:aws:sns:eu-west-1:444455556666:mailkern-test',
            'payload_encrypted' => 'x', 'size_bytes' => 1, 'state' => $state, 'received_at' => $this->db->now(),
        ]);
    }
}
