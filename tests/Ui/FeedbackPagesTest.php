<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Fakes\FakeSns;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FeedbackFixtures;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * Feedback in the admin UI: the operators' "Feedback events" pages (list with its state filter and search, an
 * event's page with the body as received, Replay through a modal, nothing to edit or delete), and what owners
 * see of it: the message's new state and timeline, the connection's subscription and paused reason.
 */
final class FeedbackPagesTest extends AppTestCase
{
    use SendingFixtures;
    use FeedbackFixtures;

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    /** @return list<string> */
    private function values(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($x->query($query) ?: []));
    }

    public function testOperatorsListReadAndReplayFeedbackEvents(): void
    {
        $tenant = $this->tenant('Acme');
        $setup = $this->readyToSend($tenant);
        $this->useFakeSns();
        $sent = $this->sendOne($this->actorFor($this->member($tenant, 'owner', 'owner@example.com')), $tenant, 'reader@example.org');
        $this->feedback($setup['connection_id'], FakeSns::sesEvent('Bounce', $sent['ses_id'], $sent['id'], 'reader@example.org'));
        $this->tick();
        $this->feedback($setup['connection_id'], FakeSns::sesEvent('Delivery', 'mailkern-unknown-ses-id', null, 'other@example.org'));
        [$unmatched, $processed] = $this->values($this->dom($this->browser($op = $this->operatorSession(), 'GET', '/raw-events')), '//tr[@data-row]/@data-row');

        $list = $this->browser($op, 'GET', '/raw-events');
        self::assertSame(200, $list->status, $list->body);
        $this->assertRowMenusOutsideOverflow($list);
        $x = $this->dom($list);
        self::assertContains('Feedback events', $this->texts($x, '//nav//a'));
        self::assertSame(['Any state', 'Received', 'Processed', 'Unmatched', 'Ignored', 'Failed'], $this->texts($x, '//select[@data-filter="state"]/option'));
        self::assertSame(['Delivery', 'Unmatched'], array_slice($this->texts($x, "//tr[@data-row='$unmatched']/td"), 1, 2));
        self::assertSame(['Bounce', 'Processed', $sent['ses_id']], array_slice($this->texts($x, "//tr[@data-row='$processed']/td"), 1, 3));
        self::assertSame(['Open', 'Replay'], $this->texts($x, "//*[@data-kebab-for='$unmatched']//*[@role='menuitem']"));
        self::assertSame(['Open'], $this->texts($x, "//*[@data-kebab-for='$processed']//*[@role='menuitem']"), 'applied events are not replayed, and nothing edits or deletes');

        self::assertSame([$unmatched], $this->values($this->dom($this->browser($op, 'GET', '/raw-events', query: ['state' => 'unmatched'])), '//tr[@data-row]/@data-row'));
        self::assertSame([$processed], $this->values($this->dom($this->browser($op, 'GET', '/raw-events', query: ['q' => $sent['ses_id']])), '//tr[@data-row]/@data-row'));
        $scoped = $this->dom($this->browser($op, 'GET', '/raw-events', query: ['ses_connection_id' => $setup['connection']]));
        self::assertCount(2, $scoped->query('//tr[@data-row]'));
        self::assertStringContainsString($setup['connection'], (string) $scoped->query('//*[@data-filter-note="ses_connection_id"]')->item(0)?->textContent);
        self::assertCount(1, $this->dom($this->browser($op, 'GET', '/raw-events', query: ['q' => 'nothing-like-this']))->query('//*[@data-empty]'));

        $page = $this->dom($this->browser($op, 'GET', "/raw-events/$processed"));
        self::assertSame('Bounce', trim((string) $page->query('//h1')->item(0)?->textContent));
        self::assertSame(['Processed'], $this->texts($page, '//*[@data-state]//*[@data-badge]'));
        self::assertStringContainsString('"Type": "Notification"', (string) $page->query('//*[@data-payload]')->item(0)?->textContent);
        self::assertStringContainsString('"bounceType": "Permanent"', (string) $page->query('//*[@data-ses-record]')->item(0)?->textContent);
        self::assertSame(0, $page->query("//*[@data-kebab-for='raw-event']")->length);

        $modal = $this->dom($this->browser($op, 'GET', "/raw-events/$unmatched/replay"));
        self::assertStringContainsString('applied again exactly as it was verified', (string) $modal->query('//body')->item(0)?->textContent);
        self::assertStringContainsString('cannot be replayed', (string) $this->dom($this->browser($op, 'GET', "/raw-events/$processed/replay"))->query('//body')->item(0)?->textContent);
        $replayed = $this->browser($op, 'POST', "/raw-events/$unmatched/replay");
        self::assertSame([303, "/raw-events/$unmatched"], [$replayed->status, $replayed->headers['Location'] ?? null]);
        $after = $this->dom($this->browser($op, 'GET', "/raw-events/$unmatched"));
        self::assertSame(['Replayed. The event is now: unmatched.'], $this->texts($after, '//*[@data-toast="ok"]/span'));
        self::assertStringStartsWith('1, last', trim((string) $after->query('//*[@data-replays]')->item(0)?->textContent));
        $refused = $this->dom($this->browser($op, 'GET', '/raw-events/' . $processed . '/replay'));
        self::assertSame(1, $refused->query('//*[contains(@class, "alert-error")]')->length);
        self::assertSame(404, $this->browser($op, 'GET', '/raw-events/raw_00000000000000000000000000')->status);
    }

    public function testOwnersSeeTheOutcomeButNotTheFeedbackEvents(): void
    {
        $tenant = $this->tenant('Acme');
        $setup = $this->readyToSend($tenant);
        $this->useFakeSns();
        $ownerUser = $this->member($tenant, 'owner', 'owner@example.com');
        $sent = $this->sendOne($this->actorFor($ownerUser), $tenant, 'reader@example.org');
        $this->feedback($setup['connection_id'], FakeSns::sesEvent('Bounce', $sent['ses_id'], $sent['id'], 'reader@example.org'));
        $owner = $this->signIn($ownerUser);

        $message = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/messages/{$sent['id']}"));
        self::assertSame(['Hard bounce'], $this->texts($message, '//*[@data-state]//*[@data-badge]'));
        self::assertSame(0, $message->query('//*[@data-reason]')->length, 'A reason that only repeats the state is not shown (QA report 21).');
        self::assertStringContainsString('550 5.1.1 user unknown', (string) $message->query('//*[@data-last-error]')->item(0)?->textContent);
        $bounce = (string) $message->query('//*[@data-timeline-item="hard_bounce"]')->item(0)?->textContent;
        self::assertStringContainsString('Hard bounce: the address is suppressed', $bounce);
        self::assertStringContainsString('status 5.1.1, action failed, diagnostic smtp; 550 5.1.1 user unknown', $bounce);
        self::assertStringNotContainsString('Array', $bounce);
        $filter = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/messages", query: ['message_state' => 'hard_bounced']));
        self::assertSame([$sent['id']], $this->values($filter, '//tr[@data-row]/@data-row'));

        $connection = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/ses-connections/{$setup['connection']}"));
        self::assertSame(['not_subscribed'], $this->values($connection, '//*[@data-feedback-subscription]/@data-feedback-subscription'));
        self::assertSame(0, $connection->query('//a[contains(@href, "/raw-events")]')->length, 'only operators read feedback events');

        $this->db->execute("UPDATE ses_connections SET paused = 1, paused_reason = 'Paused by Mailkern: mailkern-test reason.' WHERE id = ?", [$setup['connection_id']]);
        $paused = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/ses-connections/{$setup['connection']}"));
        self::assertSame('Paused by Mailkern: mailkern-test reason.', trim((string) $paused->query('//*[@data-paused-reason]')->item(0)?->textContent));

        self::assertNotContains('Feedback events', $this->texts($message, '//nav//a'));
        self::assertSame(403, $this->browser($owner, 'GET', '/raw-events')->status);
        $raw = (string) $this->db->value('SELECT public_id FROM provider_raw_events');
        self::assertSame(303, $this->browser($owner, 'POST', "/raw-events/$raw/replay")->status, 'the form answers with the refusal as a flash');
        self::assertSame(0, (int) $this->db->value('SELECT replays FROM provider_raw_events'));
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'raw_event.replayed'"));

        $op = $this->operatorSession();
        $asOperator = $this->dom($this->browser($op, 'GET', "/tenants/{$tenant->publicId}/ses-connections/{$setup['connection']}"));
        self::assertSame(['/raw-events?ses_connection_id=' . $setup['connection']], $this->values($asOperator, '//*[@data-feedback-subscription]//a/@href'));
    }
}
