<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Messages\Dispatcher;
use Mailkern\SesConnections\SesConnection;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Usage\UsageRecorder;

/**
 * The sending path from a queued message to SES and back, against the recorded SES: the claim, the holds, the
 * race-safe suppression recheck, the rate buckets, the attempt ledger, retries, the timeout wait and the
 * reconcile. Adapted from HeySender (tests/Integration/DeliveryPipelineTest, commit 8e7b90f): no composing,
 * tracking or sender profiles; the late feedback of a timed-out send arrives with slice 8.
 */
final class DeliveryPipelineTest extends AppTestCase
{
    use SendingFixtures;

    private Tenant $tenant;
    private Actor $owner;
    /** @var array{connection: string, connection_id: int, domain: string, domain_id: int, from: string} */
    private array $setup;

    protected function setUp(): void
    {
        parent::setUp();
        $this->tenant = $this->tenant();
        $this->owner = $this->actorFor($this->member($this->tenant, 'owner', 'owner@example.com'));
        $this->setup = $this->readyToSend($this->tenant);
    }

    private function queue(string $to, array $input = []): string
    {
        $this->tick();
        return $this->sendAs($this->owner, $this->tenant, ['to' => [$to]] + $input)['messages'][0]->publicId;
    }

    private function dispatcher(): Dispatcher
    {
        return $this->services->dispatcher();
    }

    public function testAMessageGoesThroughTheWholePipelineOnce(): void
    {
        $id = $this->queue('Reader@Example.org', ['tags' => ['campaign' => 'welcome']]);
        self::assertSame('queued', $this->messageRow($id)['state']);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM jobs WHERE type = 'message.dispatch' AND lane = 'delivery' AND tenant_id = ?", [$this->tenant->id]));
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(1));

        self::assertSame(1, $this->runDelivery());

        self::assertSame([], $this->aws->pending());
        $call = $this->aws->calls[0];
        self::assertSame('reader@example.org', $call['args']['Destination']['ToAddresses'][0]);
        self::assertSame('news@news-published.example', $call['args']['FromEmailAddress']);
        self::assertSame('eu-west-1', $call['region']);
        self::assertContains(['Name' => 'mk_msg', 'Value' => $id], $call['args']['EmailTags']);
        self::assertContains(['Name' => 'campaign', 'Value' => 'welcome'], $call['args']['EmailTags']);
        $row = $this->messageRow($id);
        $submission = (string) $this->db->value('SELECT public_id FROM message_bodies WHERE id = ?', [$row['body_id']]);
        self::assertStringContainsString("Message-ID: <$submission@news-published.example>\r\n", $call['args']['Content']['Raw']['Data']);
        self::assertSame(['accepted', RecordingSesClient::messageId(1), 1, $this->setup['connection_id']], [$row['state'], $row['provider_message_id'], (int) $row['attempts'], (int) $row['ses_connection_id']]);
        self::assertNotNull($row['accepted_at']);
        self::assertSame(['accepted'], $this->attemptStates($id));
        self::assertSame(['queued', 'accepted'], $this->eventTypes($id));
        self::assertSame(1, $this->services->usageRecorder()->count($this->tenant->id, UsageRecorder::ACCEPTED, '2026-12-03'));
        self::assertSame(1235, (int) $this->db->value('SELECT sent_last_24h FROM ses_connections WHERE id = ?', [$this->setup['connection_id']]), 'the scripted account had sent 1234');

        // Running the queue again never sends twice.
        self::assertSame(0, $this->runDelivery());
        self::assertSame(['outcome' => 'skipped', 'state' => 'accepted'], $this->dispatcher()->dispatch($this->messageId($id), 'late-worker'));
        self::assertCount(1, $this->aws->calls);
    }

    /** Spec 15.2: two workers racing for the same message produce exactly one SES call. */
    public function testTwoWorkersRaceOneAttempt(): void
    {
        $id = $this->queue('race@example.org');
        $messageId = $this->messageId($id);
        $dispatcher = $this->dispatcher();
        $inner = null;
        // Worker B's call happens while worker A is inside the SES call.
        $this->aws->expect(SesApi::SES, 'SendEmail', function () use ($dispatcher, $messageId, &$inner): array {
            $inner = $dispatcher->dispatch($messageId, 'worker-b');
            return RecordingSesClient::sent(1);
        });
        $outer = $dispatcher->dispatch($messageId, 'worker-a');
        self::assertSame('accepted', $outer['outcome']);
        self::assertSame(['outcome' => 'skipped', 'state' => 'sending'], $inner);
        self::assertCount(1, $this->aws->calls);
        self::assertSame(['worker-a'], $this->db->column('SELECT worker FROM delivery_attempts WHERE message_id = ?', [$messageId]));
    }

    /** Spec 15.2: a timeout after SES may have accepted does not send again right away. */
    public function testTimeoutAfterPossibleAcceptanceDoesNotImmediatelyDuplicate(): void
    {
        $id = $this->queue('slow@example.org');
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::error('', 0, 'cURL error 28: Operation timed out after 10001 milliseconds', true));
        $dispatcher = $this->dispatcher();

        self::assertSame(['outcome' => 'timeout_waiting_feedback'], $dispatcher->dispatch($this->messageId($id), 'w1'));
        $row = $this->messageRow($id);
        self::assertSame('sending', $row['state']);
        self::assertStringContainsString('Waiting for its feedback', (string) $row['last_error']);
        self::assertSame(['unknown'], $this->attemptStates($id));
        self::assertSame(['queued', 'timeout'], $this->eventTypes($id));

        // Immediately: nothing is retried, neither by the stray job nor by the reconcile task.
        $this->runDelivery();
        self::assertSame('sending', $this->messageRow($id)['state']);
        self::assertSame(['requeued' => 0, 'retried' => 0, 'failed' => 0], $dispatcher->reconcile());
        $this->clock->advance('PT10M');
        self::assertSame(['requeued' => 0, 'retried' => 0, 'failed' => 0], $dispatcher->reconcile());
        self::assertCount(1, $this->aws->calls);
    }

    public function testTimeoutWithoutFeedbackRetriesOnceWithTheSameMessageIdThenFails(): void
    {
        $id = $this->queue('silent@example.org');
        $timeout = RecordingSesClient::error('', 0, 'cURL error 28: Operation timed out', true);
        $this->aws->expect(SesApi::SES, 'SendEmail', $timeout)->expect(SesApi::SES, 'SendEmail', $timeout);
        $dispatcher = $this->dispatcher();
        $dispatcher->dispatch($this->messageId($id), 'w1');

        $this->clock->advance('PT16M');
        self::assertSame(['requeued' => 0, 'retried' => 1, 'failed' => 0], $dispatcher->reconcile());
        $this->runDelivery();
        self::assertCount(2, $this->aws->calls);
        self::assertSame($this->aws->calls[0]['args']['Content']['Raw']['Data'], $this->aws->calls[1]['args']['Content']['Raw']['Data'], 'the retry sends the same bytes, so the same Message-ID, and receivers can deduplicate');

        $this->clock->advance('PT16M');
        self::assertSame(['requeued' => 0, 'retried' => 0, 'failed' => 1], $dispatcher->reconcile());
        $row = $this->messageRow($id);
        self::assertSame(['failed', 'provider_timeout'], [$row['state'], $row['reason']]);
        self::assertSame(['unknown', 'unknown'], $this->attemptStates($id));
        self::assertSame(['queued', 'timeout', 'requeued', 'timeout', 'failed'], $this->eventTypes($id));
        self::assertSame(0, $this->services->usageRecorder()->count($this->tenant->id, UsageRecorder::ACCEPTED, '2026-12-03'));
    }

    /** Spec 15.2: when the daily quota is used up, messages wait with the reason visible. */
    public function testQuotaDropBacksOffWithVisibleReason(): void
    {
        $this->db->update('ses_connections', ['max_24h_send' => 200, 'sent_last_24h' => 200], ['id' => $this->setup['connection_id']]);
        $id = $this->queue('later@example.org');
        self::assertSame(1, $this->runDelivery());
        $row = $this->messageRow($id);
        self::assertSame('queued', $row['state']);
        self::assertSame('Daily sending quota reached: 200 of 200 in the last 24 hours.', $row['last_error']);
        self::assertSame(0, (int) $row['attempts'], 'a quota wait is not a failed attempt');
        self::assertSame('2026-12-03 12:15:01.000', $row['scheduled_at']);
        self::assertSame([], $this->aws->calls);

        // The window rolls and the quota frees up: the scheduled job sends it.
        $this->db->update('ses_connections', ['sent_last_24h' => 150], ['id' => $this->setup['connection_id']]);
        self::assertSame(0, $this->runDelivery(), 'not before the wait is over');
        $this->clock->advance('PT15M');
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(1));
        self::assertSame(1, $this->runDelivery());
        self::assertSame('accepted', $this->messageRow($id)['state']);
        self::assertNull($this->messageRow($id)['last_error']);
        self::assertSame(['queued', 'held', 'accepted'], $this->eventTypes($id));
    }

    public function testRetryableErrorsBackOffAndPermanentOnesStop(): void
    {
        $dispatcher = $this->dispatcher();
        $id = $this->queue('throttle@example.org');
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::error('TooManyRequestsException', 429, 'Maximum sending rate exceeded.'));
        $out = $dispatcher->dispatch($this->messageId($id), 'w1');
        self::assertSame('deferred', $out['outcome']);
        self::assertGreaterThanOrEqual(5, $out['seconds']);
        self::assertStringStartsWith('Throttled: SES throttled the send rate', (string) $this->messageRow($id)['last_error']);
        $this->clock->advance('PT10S');
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(2));
        $this->runDelivery();
        $row = $this->messageRow($id);
        self::assertSame(['accepted', 2], [$row['state'], (int) $row['attempts']]);
        self::assertSame(['failed', 'accepted'], $this->attemptStates($id));
        self::assertSame(['queued', 'deferred', 'accepted'], $this->eventTypes($id));

        // An invalid recipient: rejected, and the address suppressed for this tenant.
        $bad = $this->queue('nobody@example.org');
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::error('BadRequestException', 400, 'Illegal address'));
        self::assertSame(['outcome' => 'rejected', 'category' => 'invalid_recipient'], $dispatcher->dispatch($this->messageId($bad), 'w1'));
        self::assertSame(['rejected', 'invalid_recipient'], [$this->messageRow($bad)['state'], $this->messageRow($bad)['reason']]);
        self::assertSame(['rejected'], $this->attemptStates($bad));
        $list = $this->services->suppressionList();
        self::assertSame(['invalid'], $list->activeReasons($this->tenant->id, (string) $list->hashOf('nobody@example.org')));
        self::assertSame('feedback', (string) $this->db->value('SELECT source FROM suppressions WHERE tenant_id = ?', [$this->tenant->id]));

        // A key revoked in AWS: the message fails and the connection shows the error.
        $revoked = $this->queue('ok@example.org');
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::error('AccessDeniedException', 403, 'The key is expired.'));
        self::assertSame(['outcome' => 'failed', 'reason' => 'provider_auth'], $dispatcher->dispatch($this->messageId($revoked), 'w1'));
        self::assertStringContainsString('expired', (string) $this->db->value('SELECT last_error FROM ses_connections WHERE id = ?', [$this->setup['connection_id']]));

        // A message SES refuses for good fails at once, without retries.
        $refused = $this->queue('content@example.org');
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::error('MessageRejected', 400, 'Email address is on the account-level suppression list.'));
        self::assertSame(['outcome' => 'failed', 'reason' => 'provider_permanent'], $dispatcher->dispatch($this->messageId($refused), 'w1'));
        self::assertSame([], $this->aws->pending());
    }

    /** No pause per domain exists before slice 8 (AnomalyGuard): a paused connection and an unverified domain hold; a key that stopped working fails. */
    public function testPausedConnectionOrUnverifiedDomainWaitsAndRevokedConnectionFails(): void
    {
        $id = $this->queue('p@example.org');
        $this->db->update('ses_connections', ['paused' => 1, 'state' => 'paused', 'state_reason' => 'Paused by a person.'], ['id' => $this->setup['connection_id']]);
        $out = $this->dispatcher()->dispatch($this->messageId($id), 'w1');
        self::assertSame('deferred', $out['outcome']);
        self::assertStringContainsString('is paused. Paused by a person.', (string) $this->messageRow($id)['last_error']);
        self::assertSame(0, (int) $this->messageRow($id)['attempts']);

        $this->db->update('ses_connections', ['paused' => 0, 'state' => 'ready', 'state_reason' => 'Ready to send.'], ['id' => $this->setup['connection_id']]);
        $this->db->update('sending_domains', ['state' => 'failing', 'state_reason' => 'DNS no longer shows the DKIM records.'], ['id' => $this->setup['domain_id']]);
        $this->clock->advance('PT16M');
        $this->runDelivery();
        self::assertSame('queued', $this->messageRow($id)['state']);
        self::assertStringContainsString('is failing. DNS no longer shows', (string) $this->messageRow($id)['last_error']);

        $this->db->update('sending_domains', ['state' => 'verified'], ['id' => $this->setup['domain_id']]);
        $this->db->update('ses_connections', ['state' => 'credentials_invalid', 'state_reason' => 'AWS refused the key.'], ['id' => $this->setup['connection_id']]);
        $this->clock->advance('PT16M');
        $this->runDelivery();
        $row = $this->messageRow($id);
        self::assertSame(['failed', 'sender_unavailable'], [$row['state'], $row['reason']]);
        self::assertSame([], $this->aws->calls);
        self::assertSame(['queued', 'held', 'held', 'failed'], $this->eventTypes($id), 'one event per reason, not one per check');
    }

    public function testAHoldThatRepeatsIsOneEvent(): void
    {
        $id = $this->queue('waits@example.org');
        $this->db->update('sending_domains', ['state' => 'verifying', 'state_reason' => 'Waiting for DNS.'], ['id' => $this->setup['domain_id']]);
        foreach (range(1, 3) as $check) {
            $this->clock->advance('PT16M');
            $this->runDelivery();
        }
        self::assertSame(['queued', 'held'], $this->eventTypes($id));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM jobs WHERE type = 'message.dispatch' AND state = 'queued'"), 'one job waits; held messages do not pile up jobs');
    }

    public function testConnectionRateLimitRequeuesWithoutAnAttempt(): void
    {
        $this->db->update('ses_connections', ['max_send_rate' => 1], ['id' => $this->setup['connection_id']]);
        $this->services->rateLimiter()->reset('send:conn:' . $this->setup['connection_id']);
        $dispatcher = $this->dispatcher();
        $m1 = $this->queue('r1@example.org');
        $m2 = $this->queue('r2@example.org');
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(1));
        self::assertSame('accepted', $dispatcher->dispatch($this->messageId($m1), 'w1')['outcome']);
        self::assertSame(['outcome' => 'rate_limited', 'limit' => 'send:conn:' . $this->setup['connection_id']], $dispatcher->dispatch($this->messageId($m2), 'w1'));
        $row = $this->messageRow($m2);
        self::assertSame(['queued', 0], [$row['state'], (int) $row['attempts']]);
        self::assertSame([], $this->attemptStates($m2));
        self::assertCount(1, $this->aws->calls);
    }

    public function testTheSendRateRefillsByTheApplicationClockNotTheMachinesSpeed(): void
    {
        // The connection's bucket at 9.8 a second holds a burst of 9. With the clock standing still nothing refills,
        // however long the machine takes; one second on the clock refills it.
        $limiter = $this->services->rateLimiter();
        $key = 'send:conn:' . $this->setup['connection_id'];
        $granted = 0;
        for ($i = 0; $i < 10; $i++) {
            $granted += $limiter->acquire($key, 1, 9.8, 9);
        }
        self::assertSame(9, $granted);
        usleep(250_000);
        self::assertSame(0, $limiter->acquire($key, 1, 9.8, 9), 'real time passing refills nothing');
        $this->clock->advance('PT1S');
        self::assertSame(9, $limiter->acquire($key, 20, 9.8, 9), 'a second on the clock refills up to the burst, not past it');
    }

    public function testASuppressionAddedWhileQueuedStopsTheSendInsideTheClaim(): void
    {
        $id = $this->queue('changed.mind@example.org');
        $this->services->suppressionService()->create($this->owner, $this->tenant->publicId, ['email' => 'changed.mind@example.org', 'reason' => 'unsubscribed']);
        self::assertSame(['outcome' => 'suppressed', 'reason' => 'suppressed:unsubscribed'], $this->dispatcher()->dispatch($this->messageId($id), 'w1'));
        self::assertSame('suppressed', $this->messageRow($id)['state']);
        self::assertSame([], $this->attemptStates($id));
        self::assertSame([], $this->aws->calls);
    }

    public function testReconcileRecoversDeadWorkers(): void
    {
        $id = $this->queue('orphan@example.org');
        // A worker claimed the message and died before calling SES: its lease ran out.
        $this->db->execute("UPDATE messages SET state = 'preparing', attempts = 1, lease_owner = 'dead-worker', lease_until = ? WHERE public_id = ?", ['2026-12-03 11:00:00.000', $id]);
        $this->db->execute("UPDATE jobs SET state = 'completed' WHERE type = 'message.dispatch'");
        self::assertSame(['requeued' => 1, 'retried' => 0, 'failed' => 0], $this->dispatcher()->reconcile());
        $row = $this->messageRow($id);
        self::assertSame(['queued', 0, null], [$row['state'], (int) $row['attempts'], $row['lease_owner']]);
        self::assertSame(['queued', 'requeued'], $this->eventTypes($id));

        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(1));
        self::assertSame(1, $this->runDelivery());
        self::assertSame('accepted', $this->messageRow($id)['state']);

        // The scheduler runs the reconcile every minute.
        $task = new \Mailkern\Jobs\Tasks\DeliveryReconcileTask($this->dispatcher());
        self::assertSame(['delivery.reconcile', 60], [$task->name(), $task->intervalSeconds()]);
    }

    public function testRatesAndBackoff(): void
    {
        $connection = $this->services->sesConnectionRepository()->byId($this->setup['connection_id']);
        self::assertInstanceOf(SesConnection::class, $connection);
        self::assertEqualsWithDelta(9.8, Dispatcher::rateFor($connection), 0.001, '70% of the 14 a second SES grants');
        $this->db->update('ses_connections', ['max_send_rate' => null], ['id' => $this->setup['connection_id']]);
        self::assertSame(1.0, Dispatcher::rateFor($this->services->sesConnectionRepository()->byId($this->setup['connection_id'])));
        self::assertSame([30, 60, 120, 240, 3600], [Dispatcher::backoff(1), Dispatcher::backoff(2), Dispatcher::backoff(3), Dispatcher::backoff(4), Dispatcher::backoff(9)]);
    }
}
