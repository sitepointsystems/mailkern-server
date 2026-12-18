<?php

declare(strict_types=1);

namespace Mailkern\Tests\Isolation;

use Mailkern\Tests\Fakes\FakeSns;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FeedbackFixtures;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * Feedback never crosses tenants: a signed notification on one tenant's connection that names another
 * tenant's message (by the id SES gave it or by its mk_msg tag) matches nothing, moves nothing and suppresses
 * nothing, and its raw event belongs to the tenant whose connection received it.
 */
final class FeedbackIsolationTest extends AppTestCase
{
    use SendingFixtures;
    use FeedbackFixtures;

    public function testFeedbackOnOneTenantsConnectionNeverMatchesAnotherTenantsMessage(): void
    {
        $mine = $this->tenant('Mine');
        $theirs = $this->tenant('Theirs');
        $mySetup = $this->readyToSend($mine);
        $theirSetup = $this->readyToSend($theirs, 'theirs-published.example');
        $this->useFakeSns();
        $sent = $this->sendOne($this->actorFor($this->member($mine, 'owner', 'owner@example.com')), $mine, 'reader@example.org');

        $complaint = FakeSns::sesEvent('Complaint', $sent['ses_id'], $sent['id'], 'reader@example.org');
        self::assertSame('unmatched', $this->feedback($theirSetup['connection_id'], $complaint)['outcome']);
        self::assertSame('accepted', $this->messageRow($sent['id'])['state']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM suppressions'));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM delivery_events WHERE type = ?', ['complained']));
        self::assertSame($theirs->id, (int) $this->db->value('SELECT tenant_id FROM provider_raw_events'));
        self::assertFalse($this->services->sesConnectionRepository()->byId($mySetup['connection_id'])?->paused);

        // The tenant's own connection applies the same event.
        self::assertSame('processed', $this->feedback($mySetup['connection_id'], $complaint)['outcome']);
        self::assertSame('complained', $this->messageRow($sent['id'])['state']);
        self::assertSame([$mine->id], array_map('intval', array_column($this->db->rows('SELECT tenant_id FROM suppressions'), 'tenant_id')));

        // Another tenant's token with this tenant's topic is refused as any foreign topic is.
        $before = $this->rawEventCount();
        $crossed = $this->services->snsIngestService()->handle($this->tokenOf($theirSetup['connection_id']), FakeSns::body($this->sns->notification($this->topicOf($mySetup['connection_id']), $complaint)));
        self::assertSame([403, 'not_accepted'], [$crossed['status'], $crossed['outcome']]);
        self::assertSame($before, $this->rawEventCount());
    }

    /**
     * The same SES record reported on two tenants' connections (two accounts can hand out the same message id,
     * and the browser proof's fake does) applies to each tenant's own message: one tenant's event never makes
     * the other's look already applied.
     */
    public function testTheSameRecordOnTwoTenantsConnectionsAppliesToEachOnce(): void
    {
        $mine = $this->tenant('Mine');
        $theirs = $this->tenant('Theirs');
        $mySetup = $this->readyToSend($mine);
        $myAws = $this->aws;
        $theirSetup = $this->readyToSend($theirs, 'theirs-published.example');
        $this->useFakeSns();
        $this->services->useSesApis($myAws);
        $this->aws = $myAws;
        $myMessage = $this->sendOne($this->actorFor($this->member($mine, 'owner', 'owner@example.com')), $mine, 'reader@example.org');
        $theirMessage = $this->sendOne($this->actorFor($this->member($theirs, 'owner', 'owner@example.net')), $theirs, 'reader@example.org', 'news@theirs-published.example');
        $this->db->execute('UPDATE messages SET provider_message_id = ? WHERE public_id = ?', [$myMessage['ses_id'], $theirMessage['id']]);

        $bounce = FakeSns::sesEvent('Bounce', $myMessage['ses_id'], null, 'reader@example.org');
        self::assertSame('processed', $this->feedback($mySetup['connection_id'], $bounce)['outcome']);
        self::assertSame('processed', $this->feedback($theirSetup['connection_id'], $bounce)['outcome']);
        self::assertSame('hard_bounced', $this->messageRow($myMessage['id'])['state']);
        self::assertSame('hard_bounced', $this->messageRow($theirMessage['id'])['state']);
        self::assertEqualsCanonicalizing([$mine->id, $theirs->id], array_map('intval', array_column($this->db->rows('SELECT tenant_id FROM suppressions'), 'tenant_id')));
        self::assertSame(2, (int) $this->db->value("SELECT COUNT(*) FROM delivery_events WHERE type = 'hard_bounce'"));

        // Redelivered on either: nothing twice.
        self::assertSame('processed', $this->feedback($theirSetup['connection_id'], $bounce)['outcome']);
        self::assertSame(2, (int) $this->db->value("SELECT COUNT(*) FROM delivery_events WHERE type = 'hard_bounce'"));
    }
}
