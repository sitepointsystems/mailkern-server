<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Feedback\AnomalyGuard;
use Mailkern\SesConnections\ConnectionState;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeSns;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FeedbackFixtures;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * The AnomalyGuard on real feedback: complaints and hard bounces over the limit pause the SES connection
 * (Mailkern's sending domains have no paused state, so the plan's "pauses the domain" is the connection the
 * domain sends through), every message on it waits, and a person resumes it.
 */
final class AnomalyGuardTest extends AppTestCase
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

    /**
     * $real messages sent through the pipeline (feedback can name them), and copies of the first one up to
     * $total, accepted through the same connection. Sending all of them for real would meet the connection's
     * rate limit, which is not what this test is about.
     *
     * @return list<array{id: string, ses_id: string}> the real ones
     */
    private function sendMany(int $real, int $total): array
    {
        $sent = [];
        for ($i = 1; $i <= $real; $i++) {
            $sent[] = $this->sendOne($this->owner, $this->tenant, sprintf('reader%03d@example.org', $i));
        }
        for ($i = $real + 1; $i <= $total; $i++) {
            $this->db->execute(
                "INSERT INTO messages (public_id, tenant_id, body_id, sending_domain_id, ses_connection_id, from_email, to_email_encrypted, to_email_hash, subject, tags, state, attempts, provider_message_id, accepted_at, version, created_at, created_by_type, created_by_id, created_by_label, updated_at)"
                . " SELECT CONCAT('msg_COPY', LPAD(?, 22, '0')), tenant_id, body_id, sending_domain_id, ses_connection_id, from_email, to_email_encrypted, SHA2(?, 256), subject, tags, 'accepted', 1, CONCAT('ses-copy-', ?), accepted_at, 1, created_at, created_by_type, created_by_id, created_by_label, updated_at FROM messages WHERE public_id = ?",
                [$i, "copy$i", $i, $sent[0]['id']],
            );
        }
        return $sent;
    }

    public function testTheGuardPausesTheConnectionAndItsMessagesWait(): void
    {
        $sent = $this->sendMany(10, 60);
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Complaint', $sent[7]['ses_id'], $sent[7]['id'], 'reader008@example.org'));

        $connection = $this->services->sesConnectionRepository()->byId($this->setup['connection_id']);
        self::assertTrue($connection?->paused);
        self::assertSame(ConnectionState::PAUSED, $connection?->state);
        self::assertStringStartsWith('Paused by Mailkern: the complaint rate was 1.67% over the last 60 messages', (string) $connection?->pausedReason);
        self::assertStringContainsString('untick Paused', (string) $connection?->stateReason);
        $audit = $this->db->row("SELECT actor_type, detail FROM audit_events WHERE action = 'ses_connection.auto_paused'");
        self::assertSame('system', $audit['actor_type']);
        self::assertSame(60, json_decode((string) $audit['detail'], true)['health']['sent']);

        // Messages on the connection wait; nothing reaches SES.
        $this->tick();
        $held = $this->sendAs($this->owner, $this->tenant, ['to' => ['next@example.org']])['messages'][0]->publicId;
        $this->runDelivery();
        self::assertSame('queued', $this->messageRow($held)['state']);
        self::assertStringContainsString('Paused by Mailkern', (string) $this->messageRow($held)['last_error']);

        // A further complaint does not pause twice.
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Complaint', $sent[8]['ses_id'], $sent[8]['id'], 'reader009@example.org'));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'ses_connection.auto_paused'"));

        // The owner cleans the list and resumes: the reason goes, the held message is sent.
        $version = (int) $this->db->value('SELECT version FROM ses_connections WHERE id = ?', [$this->setup['connection_id']]);
        $resumed = $this->services->sesConnectionService()->update($this->operatorActor(), $this->tenant->publicId, $this->setup['connection'], $version, ['paused' => false]);
        self::assertFalse($resumed->paused);
        self::assertNull($resumed->pausedReason);
        self::assertSame(ConnectionState::READY, $resumed->state);
        self::assertContains($resumed->state, ConnectionState::SENDING, 'the held message goes at its next check');
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM jobs WHERE type = 'message.dispatch' AND state = 'queued' AND JSON_EXTRACT(payload, '$.message_id') = ?", [$this->messageId($held)]));
    }

    public function testHardBouncesOverFivePercentPauseAndSmallSamplesNeverDo(): void
    {
        $sent = $this->sendMany(10, 12);
        foreach (array_slice($sent, 0, 6) as $i => $s) {
            $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Bounce', $s['ses_id'], $s['id'], sprintf('reader%03d@example.org', $i + 1)));
        }
        self::assertFalse($this->services->sesConnectionRepository()->byId($this->setup['connection_id'])?->paused, 'half bounced, but 12 messages are too few to judge');
        self::assertSame(6, $this->services->anomalyGuard()->health($this->setup['connection_id'])['hard_bounced']);

        // 60 accepted in all, 6 hard bounces: 10 %.
        for ($i = 13; $i <= 60; $i++) {
            $this->db->execute(
                "INSERT INTO messages (public_id, tenant_id, body_id, sending_domain_id, ses_connection_id, from_email, to_email_encrypted, to_email_hash, subject, state, attempts, provider_message_id, accepted_at, version, created_at, created_by_type, created_by_label, updated_at)"
                . " SELECT CONCAT('msg_MORE', LPAD(?, 22, '0')), tenant_id, body_id, sending_domain_id, ses_connection_id, from_email, to_email_encrypted, SHA2(?, 256), subject, 'delivered', 1, CONCAT('ses-more-', ?), accepted_at, 1, created_at, created_by_type, created_by_label, updated_at FROM messages WHERE public_id = ?",
                [$i, "more$i", $i, $sent[9]['id']],
            );
        }
        self::assertTrue($this->services->anomalyGuard()->evaluate($this->setup['connection_id']));
        self::assertStringContainsString('hard bounce rate was 10.0%', (string) $this->services->sesConnectionRepository()->byId($this->setup['connection_id'])?->pausedReason);
        self::assertFalse($this->services->anomalyGuard()->evaluate($this->setup['connection_id']), 'already paused');
    }

    public function testTheHealthWindowIsTheLastDay(): void
    {
        $this->sendMany(1, 3);
        self::assertSame(3, $this->services->anomalyGuard()->health($this->setup['connection_id'])['sent']);
        $this->clock->advance('PT25H');
        self::assertSame(0, $this->services->anomalyGuard()->health($this->setup['connection_id'])['sent']);
        self::assertSame(AnomalyGuard::MIN_SAMPLE, 50);
    }
}
