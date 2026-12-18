<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeSns;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FeedbackFixtures;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * Work item #291: an address that keeps soft-bouncing is suppressed, by the tenant's rule (Mailkern's default:
 * soft bounces on 3 different UTC days within 14, with no delivery in between), with reason soft_bounced and
 * source feedback, through the real SNS ingestion, ledger and suppression list.
 */
final class SoftBounceRuleTest extends AppTestCase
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
        $this->tenant = $this->tenant('mailkern-soft');
        $this->owner = $this->actorFor($this->member($this->tenant, 'owner', 'mailkern-owner@example.com'));
        $this->setup = $this->readyToSend($this->tenant);
        $this->useFakeSns();
    }

    public function testAnAddressThatSoftBouncesOnThreeDifferentDaysIsSuppressed(): void
    {
        $address = 'mailkern-full@example.org';
        $this->softBounceOn($address, '2026-11-25T09:00:00.000Z');
        $this->softBounceOn($address, '2026-11-27T09:00:00.000Z');
        self::assertSame([], $this->suppressed($address), 'two days are not enough');

        $last = $this->softBounceOn($address, '2026-12-01T09:00:00.000Z');
        self::assertSame(['soft_bounced'], $this->suppressed($address));
        $row = $this->db->row('SELECT reason, source, note FROM suppressions WHERE tenant_id = ?', [$this->tenant->id]) ?? [];
        self::assertSame(['soft_bounced', 'feedback'], [$row['reason'], $row['source']]);
        self::assertSame("Soft bounces on 3 different days within 14 days, with no delivery in between; the last for $last.", $row['note']);
        self::assertSame(['system', '{"reason":"soft_bounced","source":"feedback"}'], array_values($this->db->row("SELECT actor_type, detail FROM audit_events WHERE action = 'suppression.created'") ?? []));
        self::assertSame('soft_bounced', $this->messageRow($last)['state'], 'the message itself stays a soft bounce');

        // The next message to the address is never handed to SES.
        self::assertSame('suppressed', $this->sendAs($this->owner, $this->tenant, ['to' => [$address]])['messages'][0]->state);
    }

    public function testABurstOnOneDayNeverSuppresses(): void
    {
        $address = 'mailkern-busy@example.org';
        foreach (['08:00', '11:00', '14:00', '17:00', '23:59'] as $time) {
            $this->softBounceOn($address, "2026-12-02T$time:00.000Z");
        }
        self::assertSame([], $this->suppressed($address), 'five soft bounces, one day');
        $this->softBounceOn($address, '2026-12-03T00:01:00.000Z');
        self::assertSame([], $this->suppressed($address), 'two days');
    }

    public function testADeliveryInBetweenStartsTheCountAgain(): void
    {
        $address = 'mailkern-flaky@example.org';
        $this->softBounceOn($address, '2026-11-24T09:00:00.000Z');
        $this->softBounceOn($address, '2026-11-25T09:00:00.000Z');
        $delivered = $this->sendOne($this->owner, $this->tenant, $address);
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Delivery', $delivered['ses_id'], $delivered['id'], $address, ['delivery' => ['timestamp' => '2026-11-26T09:00:00.000Z']]));
        $this->softBounceOn($address, '2026-11-27T09:00:00.000Z');
        $this->softBounceOn($address, '2026-11-28T09:00:00.000Z');
        self::assertSame([], $this->suppressed($address), 'two days since the delivery');
        $this->softBounceOn($address, '2026-11-29T09:00:00.000Z');
        self::assertSame(['soft_bounced'], $this->suppressed($address));
    }

    public function testBouncesOutsideTheWindowDoNotCount(): void
    {
        $address = 'mailkern-rare@example.org';
        $this->softBounceOn($address, '2026-11-01T09:00:00.000Z');
        $this->softBounceOn($address, '2026-11-10T09:00:00.000Z');
        $this->softBounceOn($address, '2026-11-30T09:00:00.000Z');
        self::assertSame([], $this->suppressed($address), 'three days, but never three within 14 days');
    }

    public function testReleasingTheSuppressionStartsTheCountAgain(): void
    {
        $address = 'mailkern-back@example.org';
        foreach (['2026-11-20', '2026-11-21', '2026-11-22'] as $day) {
            $this->softBounceOn($address, "{$day}T09:00:00.000Z");
        }
        $id = (string) $this->db->value('SELECT public_id FROM suppressions WHERE tenant_id = ?', [$this->tenant->id]);
        $this->services->suppressionService()->delete($this->owner, $this->tenant->publicId, $id);
        self::assertSame([], $this->suppressed($address));

        $this->tick();
        $this->softBounceOn($address, '2026-12-03T13:00:00.000Z');
        self::assertSame([], $this->suppressed($address), 'one soft bounce after the release does not suppress again');
    }

    public function testTheTenantsOwnRuleApplies(): void
    {
        // The tenant's own rule: two days within three.
        $op = $this->operatorActor();
        $this->services->tenantService()->update($op, $this->tenant->publicId, 1, ['soft_bounces' => ['bounce_days' => 2, 'within_days' => 3]]);
        $address = 'mailkern-strict@example.org';
        $this->softBounceOn($address, '2026-12-01T09:00:00.000Z');
        $this->softBounceOn($address, '2026-12-02T09:00:00.000Z');
        self::assertSame(['soft_bounced'], $this->suppressed($address));
        self::assertStringContainsString('2 different days within 3 days', (string) $this->db->value("SELECT note FROM suppressions WHERE reason = 'soft_bounced'"));
    }

    /** Sends one message to $to and has SES report a soft bounce for it at $at; returns the message's id. */
    private function softBounceOn(string $to, string $at): string
    {
        $sent = $this->sendOne($this->owner, $this->tenant, $to);
        $result = $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Bounce', $sent['ses_id'], $sent['id'], $to, ['bounce' => [
            'bounceType' => 'Transient', 'bounceSubType' => 'MailboxFull', 'timestamp' => $at, 'feedbackId' => 'mailkern-test-soft-' . $sent['ses_id'],
            'bouncedRecipients' => [['emailAddress' => $to, 'action' => 'delayed', 'status' => '4.2.2', 'diagnosticCode' => 'smtp; 452 4.2.2 mailbox full']],
        ]]));
        self::assertSame(['status' => 200, 'outcome' => 'processed'], $result);
        return $sent['id'];
    }

    /** @return list<string> */
    private function suppressed(string $address): array
    {
        return $this->services->suppressionList()->activeReasons($this->tenant->id, (string) $this->services->suppressionList()->hashOf($address));
    }
}
