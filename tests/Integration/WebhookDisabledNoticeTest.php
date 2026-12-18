<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Notices\NoticeEmailHandler;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Tests\Support\WebhookReceiver;
use Mailkern\Webhooks\WebhookEndpoint;
use Mailkern\Webhooks\WebhookService;

/**
 * Work item #304: when Mailkern disables a webhook endpoint after its failure streak, the tenant's owners are
 * told: an open notice in the app and an audit event, and an e-mail through the tenant's own sending only when
 * that is set up. Real HTTP to a receiver on 127.0.0.1, as in WebhookTest.
 */
final class WebhookDisabledNoticeTest extends AppTestCase
{
    use SendingFixtures;

    /** A URL with a secret in it: it must appear in no notice and no e-mail. */
    private const string SECRET_PATH = '/fail?token=mailkern-secret-token';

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

    public function testADisabledEndpointOpensOneNoticeAndResumingResolvesIt(): void
    {
        $tenant = $this->tenant('mailkern-hooks');
        $owner = $this->actorFor($this->member($tenant, 'owner', 'mailkern-owner@example.com'));
        $endpoint = $this->endpoint($owner, $tenant, 'Orders');

        $this->disable($endpoint);
        $notice = $this->db->row('SELECT * FROM notices WHERE tenant_id = ?', [$tenant->id]) ?? [];
        self::assertSame(['webhook_endpoint_disabled', 'webhook_endpoint', $endpoint->publicId, 'open', 'pending'], [$notice['kind'], $notice['subject_type'], $notice['subject_public_id'], $notice['state'], $notice['email_state']]);
        self::assertSame('Webhook endpoint "Orders" was disabled', $notice['title']);
        self::assertStringContainsString('Disabled after 50 consecutive failed deliveries', (string) $notice['body']);
        self::assertStringContainsString('resume it', (string) $notice['body']);
        self::assertStringNotContainsString('mailkern-secret-token', $notice['title'] . $notice['body'], 'never the URL');
        $actions = array_map('strval', $this->db->column('SELECT action FROM audit_events WHERE tenant_id = ? ORDER BY id', [$tenant->id]));
        self::assertContains('webhook_endpoint.disabled', $actions);
        self::assertContains('notice.created', $actions);

        // The e-mail job runs: the tenant's own sending is not set up, so no mail, and the notice says why.
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM jobs WHERE type = ?', [NoticeEmailHandler::TYPE]));
        $this->services->worker(['default'])->run(drain: true);
        self::assertSame(['skipped', "The tenant's own sending is not set up: it has no verified sending domain."], array_values($this->db->row('SELECT email_state, email_note FROM notices') ?? []));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM messages'));

        // More failures while disabled open no second notice.
        $id = $this->services->webhookService()->createDelivery($this->endpointNow($endpoint), null, 'evt_more', 'message.delivered', '{}', $this->clock->now());
        $this->services->webhookService()->send($id);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM notices'));

        // Resuming resolves it, by Mailkern, saying who resumed.
        $current = $this->endpointNow($endpoint);
        $fixed = $this->services->webhookService()->update($owner, $tenant->publicId, $endpoint->publicId, $current->version, ['url' => WebhookReceiver::url('/ok')]);
        $this->services->webhookService()->update($owner, $tenant->publicId, $endpoint->publicId, $fixed->version, ['paused' => false]);
        self::assertSame(['resolved', 'Resumed by mailkern-owner@example.com'], array_values($this->db->row('SELECT state, closed_by_label FROM notices') ?? []));
        self::assertContains('notice.resolved', array_map('strval', $this->db->column('SELECT action FROM audit_events')));

        // Disabled again later: a new notice.
        $this->db->execute("UPDATE webhook_endpoints SET url = ? WHERE id = ?", [WebhookReceiver::url(self::SECRET_PATH), $endpoint->id]);
        $this->disable($endpoint);
        self::assertSame(['resolved', 'open'], array_map('strval', $this->db->column('SELECT state FROM notices ORDER BY id')));
    }

    public function testTheOwnersAreToldByEmailWhenTheTenantsOwnSendingIsSetUp(): void
    {
        $tenant = $this->tenant('mailkern-sending');
        $this->readyToSend($tenant);
        $owner = $this->actorFor($this->member($tenant, 'owner', 'mailkern-first-owner@example.com'));
        $this->member($tenant, 'owner', 'mailkern-second-owner@example.com');
        $this->member($tenant, 'member', 'mailkern-member@example.com');
        $endpoint = $this->endpoint($owner, $tenant, '');

        $this->disable($endpoint);
        $this->services->worker(['default'])->run(drain: true);

        $notice = $this->db->row('SELECT public_id, title, email_state, email_note FROM notices') ?? [];
        self::assertSame('Webhook endpoint to 127.0.0.1 was disabled', $notice['title'], 'without a description, the host names it');
        self::assertSame('sent', $notice['email_state']);
        self::assertMatchesRegularExpression('/^Sent to 2 owners from notices@news-published\.example \(sub_[0-9A-Z]{26}\)\.$/', (string) $notice['email_note']);

        // One message per owner, from the tenant's own domain, in its ledger like any message; members are not told.
        $messages = $this->db->rows('SELECT to_email_hash, from_email, subject, state FROM messages ORDER BY id');
        self::assertCount(2, $messages);
        self::assertSame(['notices@news-published.example', $notice['title'], 'queued'], [$messages[0]['from_email'], $messages[0]['subject'], $messages[0]['state']]);
        $hashes = array_column($messages, 'to_email_hash');
        self::assertEqualsCanonicalizing([$this->hash('mailkern-first-owner@example.com'), $this->hash('mailkern-second-owner@example.com')], $hashes);
        $mime = $this->services->messageRepository()->bodyMime((int) $this->db->value('SELECT body_id FROM messages ORDER BY id LIMIT 1'), $tenant->id);
        self::assertStringNotContainsString('mailkern-secret-token', (string) $mime, 'never the URL');
        self::assertStringNotContainsString('http', (string) preg_replace('/^(Message-ID|Return-Path|List-Unsubscribe).*$/mi', '', (string) $mime), 'no link');

        $emailed = $this->db->row("SELECT actor_type, detail FROM audit_events WHERE action = 'notice.emailed'") ?? [];
        self::assertSame('system', $emailed['actor_type']);
        self::assertStringNotContainsString('owner@example.com', (string) $emailed['detail'], 'counts, never addresses');

        // The job running again sends nothing twice.
        $this->services->queue()->enqueue(NoticeEmailHandler::TYPE, ['notice_id' => (int) $this->db->value('SELECT id FROM notices')]);
        $this->services->worker(['default'])->run(drain: true);
        self::assertSame(2, (int) $this->db->value('SELECT COUNT(*) FROM messages'));
    }

    public function testAnOwnerDismissesANoticeOnce(): void
    {
        $tenant = $this->tenant('mailkern-dismiss');
        $owner = $this->actorFor($this->member($tenant, 'owner', 'mailkern-owner@example.com'));
        $endpoint = $this->endpoint($owner, $tenant, 'Orders');
        $this->disable($endpoint);
        $id = (string) $this->db->value('SELECT public_id FROM notices');

        $dismissed = $this->services->noticeService()->dismiss($owner, $tenant->publicId, $id);
        self::assertSame(['dismissed', 'mailkern-owner@example.com'], [$dismissed->state, $dismissed->closedByLabel]);
        $again = $this->services->noticeService()->dismiss($owner, $tenant->publicId, $id);
        self::assertSame($dismissed->closedAt, $again->closedAt, 'dismissing twice changes nothing');
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'notice.dismissed'"));

        // A dismissed notice is not resolved later; the endpoint's own state is unchanged by a dismissal.
        self::assertSame('disabled', $this->endpointNow($endpoint)->state);
        $this->services->webhookService()->delete($owner, $tenant->publicId, $endpoint->publicId);
        self::assertSame('dismissed', $this->db->value('SELECT state FROM notices'));
    }

    public function testALastErrorThatQuotesAUrlLosesIt(): void
    {
        $tenant = $this->tenant('mailkern-scrub');
        $owner = $this->actorFor($this->member($tenant, 'owner', 'mailkern-owner@example.com'));
        $endpoint = $this->endpoint($owner, $tenant, 'Orders');
        $notice = $this->services->noticeService()->endpointDisabled($endpoint, 'Disabled after 50 consecutive failed deliveries. Last error: '
            . $endpoint->url . ' redirected to https://elsewhere.example/x?key=mailkern-other-secret.');
        self::assertStringNotContainsString('mailkern-secret-token', $notice->body);
        self::assertStringNotContainsString('mailkern-other-secret', $notice->body);
        self::assertStringContainsString('Last error: (the endpoint URL) redirected to (a URL)', $notice->body);
    }

    public function testRetentionTakesClosedNoticesWithTheLedgerAndKeepsOpenOnes(): void
    {
        $tenant = $this->tenant('mailkern-retention');
        $owner = $this->actorFor($this->member($tenant, 'owner', 'mailkern-owner@example.com'));
        $closed = $this->endpoint($owner, $tenant, 'Closed');
        $open = $this->endpoint($owner, $tenant, 'Open');
        $this->disable($closed);
        $this->disable($open);
        $this->services->webhookService()->delete($owner, $tenant->publicId, $closed->publicId);

        $this->clock->advance('P29D');
        $fresh = $this->services->tenantRepository()->byId($tenant->id) ?? throw new \LogicException('no tenant');
        self::assertSame(0, $this->services->retentionPurge()->purgeTenant($fresh)['notices'], 'inside the ledger\'s 30 days');
        $this->clock->advance('P2D');
        self::assertSame(1, $this->services->retentionPurge()->purgeTenant($fresh)['notices']);
        self::assertSame(['open'], array_map('strval', $this->db->column('SELECT state FROM notices')), 'an open notice stays until it is closed');
    }

    private function endpoint(Actor $owner, Tenant $tenant, string $description): WebhookEndpoint
    {
        return $this->services->webhookService()->create($owner, $tenant->publicId, ['url' => WebhookReceiver::url(self::SECRET_PATH), 'description' => $description, 'event_types' => ['*']])['endpoint'];
    }

    /** One failed delivery short of the streak, then one more: Mailkern disables the endpoint. */
    private function disable(WebhookEndpoint $endpoint): void
    {
        $this->db->execute('UPDATE webhook_endpoints SET failure_streak = ? WHERE id = ?', [WebhookService::DISABLE_AFTER_STREAK - 1, $endpoint->id]);
        $this->tick();
        $id = $this->services->webhookService()->createDelivery($this->endpointNow($endpoint), null, 'evt_' . bin2hex(random_bytes(6)), 'message.delivered', '{}', $this->clock->now());
        $this->services->webhookService()->send($id);
        self::assertSame('disabled', $this->endpointNow($endpoint)->state);
    }

    private function endpointNow(WebhookEndpoint $endpoint): WebhookEndpoint
    {
        return $this->services->webhookEndpointRepository()->find($endpoint->publicId) ?? throw new \LogicException('no endpoint');
    }

    private function hash(string $email): string
    {
        return (string) $this->services->suppressionList()->hashOf($email);
    }
}
