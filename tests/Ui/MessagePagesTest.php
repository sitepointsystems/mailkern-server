<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * The messages pages: the tab, sending from the form with inline errors, the list with its state filter and the
 * submission filter, a message's page with its timeline and kebab, editing and cancelling a queued message,
 * hide, restore and erase with the typed address, what members and viewers see, and another tenant's pages.
 */
final class MessagePagesTest extends AppTestCase
{
    use SendingFixtures;

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    public function testAnOwnerSendsEditsCancelsHidesRestoresAndErasesAMessage(): void
    {
        $tenant = $this->tenant('Acme');
        $this->readyToSend($tenant);
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/messages";

        $empty = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame('Messages', trim((string) $empty->query('//h1')->item(0)?->textContent));
        self::assertSame(['Messages'], $this->texts($empty, '//*[@data-tenant-tabs]/a[@aria-current="page"]'));
        self::assertSame(['Send message'], $this->texts($empty, '//*[@data-header-actions]/a'));
        self::assertSame(['Any state', 'Queued', 'Preparing', 'Sending', 'Accepted', 'Delayed', 'Delivered', 'Soft bounce', 'Hard bounce', 'Complaint', 'Suppressed', 'Rejected', 'Failed', 'Cancelled'], $this->texts($empty, '//select[@data-filter="message_state"]/option'));

        $form = $this->dom($this->browser($owner, 'GET', "$base/new"));
        self::assertSame('Send message', trim((string) $form->query('//h1')->item(0)?->textContent));
        self::assertSame(['from', 'from_name', 'to', 'subject', 'text', 'html', 'reply_to', 'tags', 'scheduled_at'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($form->query('//form[@data-validate]//*[@data-field]/@data-field') ?: [])));
        self::assertSame(1, $form->query('//textarea[@name="to"]')->length);

        $bad = $this->browser($owner, 'POST', $base, ['from' => 'news@unknown.example', 'to' => 'a@example.org', 'subject' => 'Hello', 'text' => 'Hi', 'html' => '', 'from_name' => '', 'reply_to' => '', 'tags' => '', 'scheduled_at' => '']);
        self::assertSame(422, $bad->status, $bad->body);
        $badForm = $this->dom($bad);
        self::assertStringContainsString('not one of this tenant', (string) $badForm->query('//*[@data-error-for="from"]')->item(0)?->textContent);
        self::assertSame('a@example.org', trim((string) $badForm->query('//textarea[@name="to"]')->item(0)?->textContent), 'The form keeps what was typed.');
        $badTag = $this->dom($this->browser($owner, 'POST', $base, ['from' => 'news@news-published.example', 'to' => 'a@example.org', 'subject' => 'Hello', 'text' => 'Hi', 'tags' => 'no equals sign']));
        self::assertStringContainsString('A tag name is', (string) $badTag->query('//*[@data-error-for="tags"]')->item(0)?->textContent);

        // Two recipients: the list of the submission. One recipient: the message's page.
        $two = $this->browser($owner, 'POST', $base, ['from' => 'news@news-published.example', 'from_name' => 'Acme news', 'to' => "a@example.org,\nb@example.org", 'subject' => 'Winter sale', 'text' => 'Half price', 'html' => '', 'reply_to' => '', 'tags' => "campaign=winter\n", 'scheduled_at' => '2026-12-05T09:00']);
        $submission = (string) $this->db->value('SELECT public_id FROM message_bodies');
        self::assertSame([303, "$base?submission_id=$submission"], [$two->status, $two->headers['Location'] ?? null], $two->body);
        $listed = $this->dom($this->browser($owner, 'GET', $base, query: ['submission_id' => $submission]));
        self::assertSame(['2 messages scheduled for 5 Dec 2026, 09:00 UTC, one per recipient.'], $this->texts($listed, '//*[@data-toast="ok"]/span'));
        self::assertCount(2, $listed->query('//tr[@data-row]'));
        self::assertStringContainsString($submission, (string) $listed->query('//*[@data-filter-note="submission_id"]')->item(0)?->textContent);
        $one = $this->browser($owner, 'POST', $base, ['from' => 'news@news-published.example', 'to' => 'c@example.org', 'subject' => 'Receipt', 'text' => 'Thanks', 'html' => '<p>Thanks</p>']);
        $id = (string) $this->db->value("SELECT public_id FROM messages WHERE subject = 'Receipt'");
        self::assertSame([303, "$base/$id"], [$one->status, $one->headers['Location'] ?? null]);

        $page = $this->dom($this->browser($owner, 'GET', "$base/$id"));
        self::assertSame('Receipt', trim((string) $page->query('//h1')->item(0)?->textContent));
        self::assertSame(['Queued'], $this->texts($page, '//*[@data-state]//*[@data-badge]'));
        self::assertSame(['Queued'], array_map(static fn (string $t): string => explode(' ·', $t)[0], $this->texts($page, '//*[@data-timeline-item]/p[1]')));
        self::assertSame(['Edit', 'All recipients of this submission', 'Cancel sending'], $this->texts($page, "//*[@data-kebab-for='message']//*[@role='menuitem']"));

        $list = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame(['c@example.org', 'Receipt', 'news@news-published.example', 'Queued'], array_slice($this->texts($list, "//tr[@data-row='$id']/td"), 0, 4));
        self::assertSame(['Edit', 'Cancel sending'], $this->texts($list, "//*[@data-kebab-for='$id']//*[@role='menuitem']"), 'no Delete while it may still go out');

        $edit = $this->dom($this->browser($owner, 'GET', "$base/$id/edit"));
        self::assertSame(['tags', 'scheduled_at'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($edit->query('//form[@data-validate]//*[@data-field]/@data-field') ?: [])));
        self::assertSame(303, $this->browser($owner, 'POST', "$base/$id", ['_version' => '1', 'tags' => "order=1001\n", 'scheduled_at' => ''])->status);
        self::assertSame('{"order":"1001"}', (string) $this->db->value('SELECT tags FROM messages WHERE public_id = ?', [$id]));
        $stale = $this->browser($owner, 'POST', "$base/$id", ['_version' => '1', 'tags' => '', 'scheduled_at' => '']);
        self::assertSame(412, $stale->status);

        $modal = $this->dom($this->browser($owner, 'GET', "$base/$id/cancel"));
        self::assertStringContainsString('will not be sent to c@example.org', (string) $modal->query('//body')->item(0)?->textContent);
        self::assertSame([303, "$base/$id"], [($r = $this->browser($owner, 'POST', "$base/$id/cancel"))->status, $r->headers['Location'] ?? null]);
        $cancelled = $this->dom($this->browser($owner, 'GET', "$base/$id"));
        self::assertSame(['Message cancelled. It will not be sent.'], $this->texts($cancelled, '//*[@data-toast="ok"]/span'));
        self::assertSame(['Cancelled'], $this->texts($cancelled, '//*[@data-state]//*[@data-badge]'));
        self::assertSame(['All recipients of this submission', 'Delete'], $this->texts($cancelled, "//*[@data-kebab-for='message']//*[@role='menuitem']"));
        $filtered = $this->dom($this->browser($owner, 'GET', $base, query: ['message_state' => 'cancelled']));
        self::assertSame([$id], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($filtered->query('//tr[@data-row]/@data-row') ?: [])));
        self::assertSame('cancelled', $filtered->query('//select[@data-filter="message_state"]/option[@selected]/@value')->item(0)?->nodeValue);

        $this->browser($owner, 'POST', "$base/$id/delete");
        $deleted = $this->dom($this->browser($owner, 'GET', $base, query: ['state' => 'deleted']));
        self::assertSame(['Restore', 'Delete permanently'], $this->texts($deleted, "//*[@data-kebab-for='$id']//*[@role='menuitem']"));
        $this->browser($owner, 'POST', "$base/$id/restore");
        self::assertNull($this->db->value('SELECT deleted_at FROM messages WHERE public_id = ?', [$id]));
        $this->browser($owner, 'POST', "$base/$id/delete");

        $confirm = $this->dom($this->browser($owner, 'GET', "$base/$id/delete-permanently"));
        self::assertStringContainsString('The message itself (its MIME)', (string) $confirm->query('//body')->item(0)?->textContent);
        $token = (string) $confirm->query('//input[@name="confirm_token"]/@value')->item(0)?->nodeValue;
        $this->browser($owner, 'POST', "$base/$id/delete-permanently", ['confirm_token' => $token, 'confirm_name' => 'someone@example.com']);
        self::assertNotNull($this->db->value('SELECT id FROM messages WHERE public_id = ?', [$id]), 'Typed the wrong address: nothing is erased.');
        $this->browser($owner, 'POST', "$base/$id/delete-permanently", ['confirm_token' => $token, 'confirm_name' => 'c@example.org']);
        self::assertNull($this->db->value('SELECT id FROM messages WHERE public_id = ?', [$id]));
    }

    public function testTheTimelineShowsEachCallToSesAndWhatFollowed(): void
    {
        $tenant = $this->tenant('Acme');
        $this->readyToSend($tenant);
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $id = $this->sendAs($this->actorFor($this->services->userRepository()->liveByEmail('owner@example.com')), $tenant, ['to' => ['nobody@example.org']])['messages'][0]->publicId;
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::error('BadRequestException', 400, 'Illegal address'));
        $this->runDelivery();

        $page = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/messages/$id"));
        self::assertSame(['Rejected'], $this->texts($page, '//*[@data-state]//*[@data-badge]'));
        self::assertSame('SES refused the address.', trim((string) $page->query('//*[@data-reason]')->item(0)?->textContent));
        self::assertStringContainsString('Illegal address', (string) $page->query('//*[@data-last-error]')->item(0)?->textContent);
        self::assertSame(['queued', 'attempt_rejected', 'rejected'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($page->query('//*[@data-timeline-item]/@data-timeline-item') ?: [])));
        self::assertStringContainsString('SES call: rejected (call 1)', (string) $page->query('//*[@data-timeline-item="attempt_rejected"]')->item(0)?->textContent);
        self::assertSame(['All recipients of this submission', 'Delete'], $this->texts($page, "//*[@data-kebab-for='message']//*[@role='menuitem']"));
    }

    public function testMembersSendButDoNotDeleteViewersOnlyReadAndOtherTenantsAreHidden(): void
    {
        $tenant = $this->tenant('Acme');
        $this->readyToSend($tenant);
        $id = $this->sendAs($this->operatorActor(), $tenant)['messages'][0]->publicId;
        $base = "/tenants/{$tenant->publicId}/messages";

        $member = $this->signIn($this->member($tenant, 'member'));
        $list = $this->dom($this->browser($member, 'GET', $base));
        self::assertSame(['Send message'], $this->texts($list, '//*[@data-header-actions]/a'));
        self::assertSame(['Edit', 'Cancel sending'], $this->texts($list, "//*[@data-kebab-for='$id']//*[@role='menuitem']"));
        $this->browser($member, 'POST', "$base/$id/cancel");
        $after = $this->dom($this->browser($member, 'GET', $base));
        self::assertSame(0, $after->query("//*[@data-kebab-for='$id']")->length, 'nothing left to do for a member: no Delete');
        // A delete posted anyway: the API refuses it and the page says why.
        self::assertSame(303, $this->browser($member, 'POST', "$base/$id/delete")->status);
        self::assertStringContainsString('messages:delete', implode(' ', $this->texts($this->dom($this->browser($member, 'GET', $base)), '//*[@data-toast="error"]/span')));
        self::assertNull($this->db->value('SELECT deleted_at FROM messages WHERE public_id = ?', [$id]), 'the API refused the delete');

        $viewer = $this->signIn($this->member($tenant, 'viewer'));
        $read = $this->dom($this->browser($viewer, 'GET', $base));
        self::assertSame(0, $read->query('//*[@data-header-actions]')->length);
        self::assertSame(1, $read->query("//tr[@data-row='$id']")->length);
        self::assertSame(200, $this->browser($viewer, 'GET', "$base/$id")->status);
        self::assertSame(0, $this->dom($this->browser($viewer, 'GET', "$base/$id"))->query("//*[@data-kebab-for='message']//*[@role='menuitem'][not(contains(., 'All recipients'))]")->length);

        $other = $this->tenant('Other');
        $stranger = $this->signIn($this->member($other, 'owner'));
        self::assertSame(404, $this->browser($stranger, 'GET', $base)->status);
        self::assertSame(404, $this->browser($stranger, 'GET', "$base/$id")->status);
        self::assertSame(404, $this->browser($stranger, 'GET', "/tenants/{$other->publicId}/messages/$id")->status);
    }
}
