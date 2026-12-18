<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Feedback\RawEventRepository;
use Mailkern\Feedback\SnsIngestService;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeSns;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FeedbackFixtures;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Usage\UsageRecorder;

/**
 * SES feedback through SNS into slice 7's ledger and slice 6's suppression list (docs/PLAN.md slice 8): the
 * real verifier against a fake SNS that signs for real, the recorded SES, and the database. The tests named
 * in the plan after HeySender's (tests/Integration/DeliveryFeedbackTest, commit 8e7b90f) are adapted here.
 */
final class FeedbackTest extends AppTestCase
{
    use SendingFixtures;
    use FeedbackFixtures;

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
        $this->useFakeSns();
    }

    private function suppressed(string $address): array
    {
        $hash = $this->services->suppressionList()->hashOf($address);
        return $this->services->suppressionList()->activeReasons($this->tenant->id, (string) $hash);
    }

    public function testAHardBounceSuppressesTheAddress(): void
    {
        $sent = $this->sendOne($this->owner, $this->tenant, 'Gone@Example.org');
        $result = $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Bounce', $sent['ses_id'], $sent['id'], 'gone@example.org'));

        self::assertSame(['status' => 200, 'outcome' => 'processed'], $result);
        $row = $this->messageRow($sent['id']);
        self::assertSame(['hard_bounced', 'hard_bounce', 'smtp; 550 5.1.1 user unknown'], [$row['state'], $row['reason'], $row['last_error']]);
        self::assertSame(['hard_bounced'], $this->suppressed('gone@example.org'));
        $suppression = $this->db->row('SELECT source, note FROM suppressions WHERE tenant_id = ?', [$this->tenant->id]);
        self::assertSame('feedback', $suppression['source']);
        self::assertStringContainsString($sent['id'], (string) $suppression['note']);
        self::assertSame(['queued', 'accepted', 'hard_bounce'], $this->eventTypes($sent['id']));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'suppression.created' AND actor_type = 'system'"));

        // The next message to the address is never handed to SES.
        $next = $this->sendAs($this->owner, $this->tenant, ['to' => ['gone@example.org']]);
        self::assertSame('suppressed', $next['messages'][0]->state);
    }

    public function testAComplaintSuppressesTheAddressAndWinsOverABounce(): void
    {
        $first = $this->sendOne($this->owner, $this->tenant, 'angry@example.org');
        $second = $this->sendOne($this->owner, $this->tenant, 'angry@example.org');
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Bounce', $first['ses_id'], $first['id'], 'angry@example.org'));
        self::assertSame(['hard_bounced'], $this->suppressed('angry@example.org'));

        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Complaint', $second['ses_id'], $second['id'], 'angry@example.org'));
        self::assertSame(['complained'], $this->suppressed('angry@example.org'), 'the stronger reason replaces the weaker one');
        self::assertSame(['complained', 'complaint'], [$this->messageRow($second['id'])['state'], $this->messageRow($second['id'])['reason']]);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM suppressions WHERE tenant_id = ? AND deleted_at IS NULL', [$this->tenant->id]));

        // A complaint after delivery still wins: it ranks above delivered.
        $third = $this->sendOne($this->owner, $this->tenant, 'later@example.org');
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Delivery', $third['ses_id'], $third['id'], 'later@example.org'));
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Complaint', $third['ses_id'], $third['id'], 'later@example.org'));
        self::assertSame('complained', $this->messageRow($third['id'])['state']);
        self::assertSame(['complained'], $this->suppressed('later@example.org'));
    }

    /** HeySender: testProjectionMovesForwardOnlyAndDuplicatesAreIgnored. */
    public function testProjectionMovesForwardOnlyAndDuplicatesAreIgnored(): void
    {
        $sent = $this->sendOne($this->owner, $this->tenant, 'reader@example.org');
        $connection = $this->setup['connection_id'];
        $delivered = $this->sns->notification($this->topicOf($connection), FakeSns::sesEvent('Delivery', $sent['ses_id'], $sent['id']));

        self::assertSame(['status' => 200, 'outcome' => 'processed'], $this->services->snsIngestService()->handle($this->tokenOf($connection), FakeSns::body($delivered)));
        $row = $this->messageRow($sent['id']);
        self::assertSame(['delivered', null, null], [$row['state'], $row['reason'], $row['last_error']]);
        self::assertSame('2026-12-03 12:00:02.000', $row['delivered_at']);

        // SNS delivers the same message again: acknowledged, nothing changes.
        self::assertSame(['status' => 200, 'outcome' => 'duplicate'], $this->services->snsIngestService()->handle($this->tokenOf($connection), FakeSns::body($delivered)));
        self::assertSame(1, $this->rawEventCount());

        // The same SES event in a new SNS message (SES published it twice): stored, recognised, applied once.
        self::assertSame(['status' => 200, 'outcome' => 'processed'], $this->feedback($connection, FakeSns::sesEvent('Delivery', $sent['ses_id'], $sent['id'])));
        self::assertSame(2, $this->rawEventCount());
        self::assertSame('Already applied before.', $this->db->value('SELECT note FROM provider_raw_events ORDER BY id DESC LIMIT 1'));

        // An older, weaker report (the Send event, a delay) is recorded but never moves the message back.
        $this->feedback($connection, FakeSns::sesEvent('Send', $sent['ses_id'], $sent['id']));
        $this->feedback($connection, FakeSns::sesEvent('DeliveryDelay', $sent['ses_id'], $sent['id']));
        self::assertSame('delivered', $this->messageRow($sent['id'])['state']);
        self::assertSame(['queued', 'accepted', 'delivered', 'accepted', 'delayed'], $this->eventTypes($sent['id']));
        self::assertSame(1, $this->services->usageRecorder()->count($this->tenant->id, UsageRecorder::ACCEPTED, '2026-12-03'));
    }

    public function testSoftBouncesAndDelaysAreRecordedButNeverSuppress(): void
    {
        $sent = $this->sendOne($this->owner, $this->tenant, 'full@example.org');
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('DeliveryDelay', $sent['ses_id'], $sent['id'], 'full@example.org'));
        self::assertSame(['delayed', 'delivery_delay'], [$this->messageRow($sent['id'])['state'], $this->messageRow($sent['id'])['reason']]);

        $this->feedback($this->setup['connection_id'], FakeSns::softBounce($sent['ses_id'], $sent['id'], 'full@example.org'));
        $row = $this->messageRow($sent['id']);
        self::assertSame(['soft_bounced', 'soft_bounce', 'smtp; 452 4.2.2 mailbox full'], [$row['state'], $row['reason'], $row['last_error']]);
        self::assertSame([], $this->suppressed('full@example.org'), 'the mailbox may take the next message');
        self::assertSame(1, $this->services->anomalyGuard()->health($this->setup['connection_id'])['soft_bounced'], 'counted in the connection\'s health');

        // A delivery after the soft bounce: the message arrived after all.
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Delivery', $sent['ses_id'], $sent['id'], 'full@example.org'));
        self::assertSame('delivered', $this->messageRow($sent['id'])['state']);
    }

    public function testARejectAfterAcceptanceMarksTheMessageRejected(): void
    {
        $sent = $this->sendOne($this->owner, $this->tenant, 'reader@example.org');
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Reject', $sent['ses_id'], $sent['id']));
        $row = $this->messageRow($sent['id']);
        self::assertSame(['rejected', 'ses_reject', 'SES rejected the message: Bad content.'], [$row['state'], $row['reason'], $row['last_error']]);
        self::assertSame([], $this->suppressed('reader@example.org'), 'a reject is about the message, not the address');
    }

    /** HeySender: testFailedProcessingIsRetriedOnRedeliveryAndReplayable. */
    public function testFailedProcessingIsRetriedOnRedeliveryAndReplayable(): void
    {
        $sent = $this->sendOne($this->owner, $this->tenant, 'reader@example.org');
        $connection = $this->setup['connection_id'];
        $first = FakeSns::body($this->sns->notification($this->topicOf($connection), FakeSns::sesEvent('Delivery', $sent['ses_id'], $sent['id'])));
        $second = FakeSns::body($this->sns->notification($this->topicOf($connection), FakeSns::sesEvent('Complaint', $sent['ses_id'], $sent['id'])));
        $this->db->execute("CREATE TRIGGER mailkern_test_fail_event BEFORE INSERT ON delivery_events FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'event refused by test'");
        try {
            self::assertSame(['status' => 500, 'outcome' => 'failed'], $this->services->snsIngestService()->handle($this->tokenOf($connection), $first));
            self::assertSame(['status' => 500, 'outcome' => 'failed'], $this->services->snsIngestService()->handle($this->tokenOf($connection), $second));
        } finally {
            $this->db->execute('DROP TRIGGER IF EXISTS mailkern_test_fail_event');
        }
        self::assertSame(['failed', 'failed'], array_map('strval', $this->db->column('SELECT state FROM provider_raw_events ORDER BY id')));
        self::assertStringContainsString('event refused by test', (string) $this->db->value('SELECT note FROM provider_raw_events ORDER BY id LIMIT 1'));
        self::assertSame('accepted', $this->messageRow($sent['id'])['state'], 'nothing of a failed event was kept');
        self::assertSame([], $this->suppressed('reader@example.org'));

        // SNS delivers the first again: applied now, on the same row.
        self::assertSame(['status' => 200, 'outcome' => 'processed'], $this->services->snsIngestService()->handle($this->tokenOf($connection), $first));
        self::assertSame(2, $this->rawEventCount());
        self::assertSame('delivered', $this->messageRow($sent['id'])['state']);

        // An operator replays the second.
        $failed = (string) $this->db->value("SELECT public_id FROM provider_raw_events WHERE state = 'failed'");
        $replayed = $this->services->snsIngestService()->replay($this->operatorActor(), $failed);
        self::assertSame(['processed', 1], [$replayed->state, $replayed->replays]);
        self::assertSame('complained', $this->messageRow($sent['id'])['state']);
        self::assertSame(['complained'], $this->suppressed('reader@example.org'));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'raw_event.replayed' AND target_public_id = ?", [$failed]));

        // A processed event is not replayed.
        $this->assertRefused(fn () => $this->services->snsIngestService()->replay($this->operatorActor(), $failed), 409, 'not_replayable');
    }

    /** HeySender: testComplaintDuringProcessingSuppressesBeforeUnsentMessageDispatches. */
    public function testComplaintDuringProcessingSuppressesBeforeUnsentMessageDispatches(): void
    {
        $sent = $this->sendOne($this->owner, $this->tenant, 'reader@example.org');
        $this->tick();
        $queued = $this->sendAs($this->owner, $this->tenant, ['to' => ['reader@example.org']])['messages'][0]->publicId;
        self::assertSame('queued', $this->messageRow($queued)['state']);

        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Complaint', $sent['ses_id'], $sent['id']));
        $this->runDelivery();

        self::assertSame(['suppressed', 'suppressed:complained'], [$this->messageRow($queued)['state'], $this->messageRow($queued)['reason']]);
        self::assertSame([], $this->aws->pending());
        self::assertCount(1, array_filter($this->aws->operations(), static fn (string $o): bool => $o === 'sesv2:SendEmail'), 'the queued message never reached SES');
    }

    public function testTheLateFeedbackOfATimedOutSendMarksItAcceptedAndItIsNotSentAgain(): void
    {
        $this->tick();
        $id = $this->sendAs($this->owner, $this->tenant, ['to' => ['slow@example.org']])['messages'][0]->publicId;
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::error('', 0, 'cURL error 28: Operation timed out', true));
        self::assertSame(['outcome' => 'timeout_waiting_feedback'], $this->services->dispatcher()->dispatch($this->messageId($id), 'w1'));
        self::assertSame('sending', $this->messageRow($id)['state']);

        // SES did take it: its Send event knows the message only by the mk_msg tag and its own new id.
        $result = $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Send', 'ses-id-seen-only-in-feedback', $id, 'slow@example.org'));
        self::assertSame('processed', $result['outcome']);
        $row = $this->messageRow($id);
        self::assertSame(['accepted', 'ses-id-seen-only-in-feedback', null], [$row['state'], $row['provider_message_id'], $row['lease_until']]);
        self::assertSame(['accepted'], $this->attemptStates($id));
        self::assertSame(1, $this->services->usageRecorder()->count($this->tenant->id, UsageRecorder::ACCEPTED, '2026-12-03'));

        // The reconcile task never retries it now.
        $this->clock->advance('PT20M');
        self::assertSame(['requeued' => 0, 'retried' => 0, 'failed' => 0], $this->services->dispatcher()->reconcile());
        $this->runDelivery();
        self::assertSame(['sesv2:SendEmail'], $this->aws->operations());
    }

    public function testTheSubscriptionIsConfirmedOnlyForTheConnectionsOwnTopic(): void
    {
        $connection = $this->setup['connection_id'];
        $topic = $this->topicOf($connection);
        $token = $this->tokenOf($connection);
        self::assertNull($this->db->value('SELECT feedback_confirmed_at FROM ses_connections WHERE id = ?', [$connection]));

        // A SubscribeURL on another host is never opened.
        $elsewhere = $this->sns->subscriptionConfirmation($topic, 'SubscriptionConfirmation', 'https://example.org/confirm');
        self::assertSame(['status' => 200, 'outcome' => 'ignored'], $this->services->snsIngestService()->handle($token, FakeSns::body($elsewhere)));
        self::assertSame([], $this->sns->confirmed);

        $confirmation = $this->sns->subscriptionConfirmation($topic);
        self::assertSame(['status' => 200, 'outcome' => 'subscription_confirmed'], $this->services->snsIngestService()->handle($token, FakeSns::body($confirmation)));
        self::assertSame([$confirmation['SubscribeURL']], $this->sns->confirmed);
        self::assertSame('confirmed', $this->services->sesConnectionRepository()->byId($connection)?->feedbackSubscription());

        // The same topic name in another account is a foreign topic.
        $foreign = str_replace('444455556666', '999988887777', $topic);
        self::assertSame(SnsIngestService::NEUTRAL, $this->services->snsIngestService()->handle($token, FakeSns::body($this->sns->subscriptionConfirmation($foreign))));
        self::assertCount(1, $this->sns->confirmed);

        // Someone removed the subscription in the AWS console.
        $gone = $this->sns->subscriptionConfirmation($topic, 'UnsubscribeConfirmation');
        self::assertSame(['status' => 200, 'outcome' => 'unsubscribed'], $this->services->snsIngestService()->handle($token, FakeSns::body($gone)));
        $after = $this->services->sesConnectionRepository()->byId($connection);
        self::assertSame('not_subscribed', $after?->feedbackSubscription());
        self::assertStringContainsString('subscribes again', (string) $after?->lastError);

        // A confirmation SNS could not take is stored as failed, and SNS sends it again.
        $this->sns->failConfirmations = true;
        self::assertSame(500, $this->services->snsIngestService()->handle($token, FakeSns::body($this->sns->subscriptionConfirmation($topic)))['status']);
        self::assertSame('failed', $this->db->value('SELECT state FROM provider_raw_events ORDER BY id DESC LIMIT 1'));
    }

    public function testAnUnknownTokenABadSignatureOrAForeignTopicIsRefusedNeutrallyAndStoredNowhere(): void
    {
        $sent = $this->sendOne($this->owner, $this->tenant, 'reader@example.org');
        $connection = $this->setup['connection_id'];
        $token = $this->tokenOf($connection);
        $topic = $this->topicOf($connection);
        $good = $this->sns->notification($topic, FakeSns::sesEvent('Bounce', $sent['ses_id'], $sent['id']));
        $ingest = $this->services->snsIngestService();

        $tampered = $good;
        $tampered['Message'] = str_replace('Permanent', 'Transient', (string) $tampered['Message']);
        $otherRegion = $this->sns->notification(str_replace(':eu-west-1:', ':us-east-1:', $topic), FakeSns::sesEvent('Bounce', $sent['ses_id'], $sent['id']));
        $certElsewhere = $good;
        $certElsewhere['SigningCertURL'] = 'https://sns.eu-west-1.amazonaws.com.evil.example/cert.pem';
        $certOfOtherRegion = $this->sns->sign(['SigningCertURL' => FakeSns::certUrl('us-east-1')] + $good);
        foreach ([
            'unknown token' => [str_repeat('0', 40), FakeSns::body($good)],
            'malformed token' => ['../../etc', FakeSns::body($good)],
            'not SNS' => [$token, '{"hello":"world"}'],
            'not JSON' => [$token, 'Type=Notification'],
            'tampered' => [$token, FakeSns::body($tampered)],
            'topic of another region' => [$token, FakeSns::body($otherRegion)],
            'certificate on another host' => [$token, FakeSns::body($certElsewhere)],
            'certificate of another region' => [$token, FakeSns::body($certOfOtherRegion)],
        ] as $case => [$t, $body]) {
            self::assertSame(SnsIngestService::NEUTRAL, $ingest->handle($t, $body), $case);
        }
        self::assertSame(0, $this->rawEventCount());
        self::assertSame('accepted', $this->messageRow($sent['id'])['state']);
        self::assertSame([], $this->suppressed('reader@example.org'));

        // A deleted connection, and a deleted tenant, are unknown too.
        $this->db->execute('UPDATE ses_connections SET deleted_at = ? WHERE id = ?', [$this->db->now(), $connection]);
        self::assertSame(SnsIngestService::NEUTRAL, $ingest->handle($token, FakeSns::body($good)));
        $this->db->execute('UPDATE ses_connections SET deleted_at = NULL WHERE id = ?', [$connection]);
        $this->db->execute('UPDATE tenants SET deleted_at = ? WHERE id = ?', [$this->db->now(), $this->tenant->id]);
        self::assertSame(SnsIngestService::NEUTRAL, $ingest->handle($token, FakeSns::body($good)));
        self::assertSame(0, $this->rawEventCount());

        // Too large is refused before anything is looked up.
        self::assertSame(413, $ingest->handle($token, str_repeat(' ', SnsIngestService::MAX_BYTES + 1))['status']);
    }

    public function testTheRawEventIsStoredEncryptedExactlyAsReceived(): void
    {
        $sent = $this->sendOne($this->owner, $this->tenant, 'private.person@example.org');
        $notification = $this->sns->notification($this->topicOf($this->setup['connection_id']), FakeSns::sesEvent('Delivery', $sent['ses_id'], $sent['id'], 'private.person@example.org'), null, '2');
        $body = FakeSns::body($notification);
        self::assertSame(200, $this->services->snsIngestService()->handle($this->tokenOf($this->setup['connection_id']), $body)['status'], 'SignatureVersion 2 (SHA256) verifies too');

        $row = $this->db->row('SELECT * FROM provider_raw_events');
        self::assertStringNotContainsString('private.person', (string) $row['payload_encrypted']);
        self::assertSame(RawEventRepository::checksum($this->setup['connection'], (string) $notification['MessageId']), $row['checksum']);
        self::assertSame(['Notification', 'Delivery', $sent['ses_id'], 'processed', strlen($body)], [$row['sns_type'], $row['event_type'], $row['provider_message_id'], $row['state'], (int) $row['size_bytes']]);
        self::assertSame($body, $this->services->rawEventRepository()->payload((int) $row['id']));
        self::assertSame($this->tenant->id, (int) $row['tenant_id']);
    }

    public function testAnEventForAMessageOfNoMatchIsUnmatchedAndAReplayKeepsItSo(): void
    {
        $result = $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Bounce', 'ses-id-mailkern-never-sent', null, 'stranger@example.org'));
        self::assertSame(['status' => 200, 'outcome' => 'unmatched'], $result);
        self::assertSame([], $this->suppressed('stranger@example.org'), 'feedback never suppresses an address it cannot tie to a message');
        $raw = (string) $this->db->value('SELECT public_id FROM provider_raw_events');
        $replayed = $this->services->snsIngestService()->replay($this->operatorActor(), $raw);
        self::assertSame(['unmatched', 1, true], [$replayed->state, $replayed->replays, $replayed->replayable()]);

        // A test message published to the topic by hand, and an event type Mailkern does not apply.
        self::assertSame('ignored', $this->feedback($this->setup['connection_id'], ['hello' => 'from the SNS console'])['outcome']);
        self::assertSame('ignored', $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Open', 'x', null))['outcome']);
    }

    public function testACheckSubscribesTheTopicOnceTheAddressIsKnownAndAgainWhenNoConfirmationCame(): void
    {
        $connection = $this->services->sesConnectionRepository()->byId($this->setup['connection_id']);
        self::assertSame('not_subscribed', $connection?->feedbackSubscription(), 'no address known in the tests until one is set');

        $this->services->useFeedbackBaseUrl('https://mailkern.example.com/');
        $this->services->useSesApis(RecordingSesClient::scripted());
        $checked = $this->services->sesConnectionService()->check($this->operatorActor(), $this->tenant->publicId, $this->setup['connection']);
        self::assertSame('pending_confirmation', $checked->feedbackSubscription());
        self::assertSame($checked->snsTopicArn . ':mailkern-test-subscription', $checked->feedbackSubscriptionArn);
        $calls = array_values(array_filter($this->services->sesApis() instanceof RecordingSesClient ? $this->services->sesApis()->calls : [], static fn (array $c): bool => $c['operation'] === 'Subscribe'));
        self::assertSame(['TopicArn' => $checked->snsTopicArn, 'Protocol' => 'https', 'Endpoint' => 'https://mailkern.example.com/v1/feedback/ses/' . $checked->feedbackToken, 'ReturnSubscriptionArn' => true], $calls[0]['args']);

        // Within ten minutes nobody asks again; after that, a check asks SNS to send the confirmation again.
        $this->services->sesConnectionService()->check($this->operatorActor(), $this->tenant->publicId, $this->setup['connection']);
        $this->clock->advance('PT11M');
        $this->services->sesConnectionService()->check($this->operatorActor(), $this->tenant->publicId, $this->setup['connection']);
        self::assertCount(2, array_filter($this->services->sesApis()->calls, static fn (array $c): bool => $c['operation'] === 'Subscribe'));

        // Confirmed: never again.
        $this->services->snsIngestService()->handle($checked->feedbackToken, FakeSns::body($this->sns->subscriptionConfirmation((string) $checked->snsTopicArn)));
        $this->clock->advance('PT2H');
        $this->services->sesConnectionService()->check($this->operatorActor(), $this->tenant->publicId, $this->setup['connection']);
        self::assertCount(2, array_filter($this->services->sesApis()->calls, static fn (array $c): bool => $c['operation'] === 'Subscribe'));
    }

    public function testErasingTheConnectionDetachesItsRawEventsAndErasingTheTenantRemovesThem(): void
    {
        $sent = $this->sendOne($this->owner, $this->tenant, 'reader@example.org');
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Delivery', $sent['ses_id'], $sent['id']));
        $this->db->execute('DELETE FROM sending_domains WHERE id = ?', [$this->setup['domain_id']]);
        $this->db->execute('DELETE FROM ses_connections WHERE id = ?', [$this->setup['connection_id']]);
        self::assertNull($this->db->value('SELECT ses_connection_id FROM provider_raw_events'));
        $raw = (string) $this->db->value('SELECT public_id FROM provider_raw_events');
        self::assertNull($this->services->rawEventRepository()->find($raw)?->connectionPublicId);
        $this->db->execute('DELETE FROM jobs WHERE tenant_id = ?', [$this->tenant->id]);
        $this->db->execute('DELETE FROM tenants WHERE id = ?', [$this->tenant->id]);
        self::assertSame(0, $this->rawEventCount());
    }
}
