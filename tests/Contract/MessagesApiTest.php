<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;

/** /v1/tenants/{tenant}/messages over HTTP, driven by a tenant's own API key: every operation against its schema, and the refusals. */
final class MessagesApiTest extends AppTestCase
{
    use SendingFixtures;

    public function testAKeySendsAndManagesTheMessagesOfItsTenantThroughTheWholeLifecycle(): void
    {
        $tenant = $this->tenant();
        $this->readyToSend($tenant);
        $admin = $this->key($tenant, Scope::ALL, 'Admin key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/messages";

        $sent = $this->http('POST', $base, $admin, ['from' => 'news@news-published.example', 'from_name' => 'News', 'to' => ['A@Example.org', 'b@example.org'], 'subject' => 'Winter sale', 'html' => '<p>50% off</p>', 'tags' => ['campaign' => 'winter']], ['Idempotency-Key' => 'winter-1']);
        self::assertSame(201, $sent->status, $sent->body);
        $this->assertMatchesResponseSchema('messages.send', 201, $sent->body);
        self::assertSame(['submission', true, 2], [$sent->data()['object'], $sent->data()['created'], count($sent->data()['messages'])]);
        [$a, $b] = $sent->data()['messages'];
        self::assertSame(['a@example.org', 'queued', ['campaign' => 'winter'], $sent->data()['id']], [$a['to'], $a['state'], $a['tags'], $a['submission_id']]);
        self::assertStringStartsWith('Admin key (', $a['created_by']);

        $replay = $this->http('POST', $base, $admin, ['from' => 'news@news-published.example', 'from_name' => 'News', 'to' => ['A@Example.org', 'b@example.org'], 'subject' => 'Winter sale', 'html' => '<p>50% off</p>', 'tags' => ['campaign' => 'winter']], ['Idempotency-Key' => 'winter-1']);
        self::assertSame(200, $replay->status, $replay->body);
        $this->assertMatchesResponseSchema('messages.send', 200, $replay->body);
        self::assertSame([$sent->data()['id'], false], [$replay->data()['id'], $replay->data()['created']]);
        $conflict = $this->http('POST', $base, $admin, ['from' => 'news@news-published.example', 'to' => ['c@example.org'], 'subject' => 'Other', 'text' => 'x'], ['Idempotency-Key' => 'winter-1']);
        self::assertSame([409, 'idempotency_conflict'], [$conflict->status, $conflict->data()['code']]);
        $this->assertMatchesResponseSchema('messages.send', 409, $conflict->body);

        $raw = $this->http('POST', "$base/mime", $admin, ['from' => 'bounces@news-published.example', 'to' => ['c@example.org'], 'raw' => "From: News <news@news-published.example>\nTo: c@example.org\nBcc: secret@example.net\nSubject: Raw\n\nHello"]);
        self::assertSame(201, $raw->status, $raw->body);
        $this->assertMatchesResponseSchema('messages.send_mime', 201, $raw->body);
        self::assertSame('Raw', $raw->data()['messages'][0]['subject']);
        $stored = $this->services->messageRepository()->bodyMime((int) $this->db->value('SELECT body_id FROM messages WHERE public_id = ?', [$raw->data()['messages'][0]['id']]));
        self::assertStringNotContainsString('secret@example.net', $stored);
        self::assertMatchesRegularExpression('/^Date: .+\r\nMessage-ID: <sub_[0-9A-Z]{26}@news-published\.example>\r\nFrom: News/', $stored, 'the missing headers are added in front');

        // #872: each recipient's domain is kept as a keyed hash beside the address hash, filled on send, never in clear.
        $domains = $this->db->rows('SELECT to_domain_hash FROM messages WHERE tenant_id = ?', [$tenant->id]);
        self::assertSame(array_fill(0, 3, $this->services->lookupHasher()->domain('example.org')), array_column($domains, 'to_domain_hash'));

        $got = $this->http('GET', "$base/{$a['id']}", $admin);
        self::assertSame(200, $got->status);
        $this->assertMatchesResponseSchema('messages.get', 200, $got->body);
        self::assertSame('"v1"', $got->headers['ETag']);

        $list = $this->http('GET', $base, $admin, query: ['submission_id' => $sent->data()['id']]);
        $this->assertMatchesResponseSchema('messages.list', 200, $list->body);
        self::assertEqualsCanonicalizing([$a['id'], $b['id']], array_column($list->data()['data'], 'id'));
        self::assertSame([$a['id']], array_column($this->http('GET', $base, $admin, query: ['to' => 'a@example.org'])->data()['data'], 'id'));
        self::assertCount(3, $this->http('GET', $base, $admin, query: ['message_state' => 'queued'])->data()['data']);
        $badState = $this->http('GET', $base, $admin, query: ['message_state' => 'lost']);
        self::assertSame([422, '/message_state'], [$badState->status, $badState->data()['errors'][0]['pointer']]);

        $updated = $this->http('PATCH', "$base/{$a['id']}", $admin, ['tags' => ['campaign' => 'spring'], 'scheduled_at' => '2026-12-05T08:00:00Z'], ['If-Match' => '"v1"']);
        self::assertSame(200, $updated->status, $updated->body);
        $this->assertMatchesResponseSchema('messages.update', 200, $updated->body);
        self::assertSame([['campaign' => 'spring'], '2026-12-05T08:00:00.000Z', '"v2"'], [$updated->data()['tags'], $updated->data()['scheduled_at'], $updated->headers['ETag']]);
        $readOnly = $this->http('PATCH', "$base/{$a['id']}", $admin, ['subject' => 'Changed'], ['If-Match' => '"v2"']);
        self::assertSame([422, 'unknown_field'], [$readOnly->status, $readOnly->data()['errors'][0]['code']], 'the subject is not part of an update');
        self::assertSame(428, $this->http('PATCH', "$base/{$a['id']}", $admin, ['tags' => new \stdClass()])->status, 'without If-Match');

        $inFlight = $this->http('DELETE', "$base/{$a['id']}", $admin);
        self::assertSame([409, 'in_flight'], [$inFlight->status, $inFlight->data()['code']]);
        $cancelled = $this->http('POST', "$base/{$a['id']}/cancel", $admin);
        self::assertSame(200, $cancelled->status, $cancelled->body);
        $this->assertMatchesResponseSchema('messages.cancel', 200, $cancelled->body);
        self::assertSame('cancelled', $cancelled->data()['state']);

        $timeline = $this->http('GET', "$base/{$a['id']}/timeline", $admin);
        self::assertSame(200, $timeline->status, $timeline->body);
        $this->assertMatchesResponseSchema('messages.timeline', 200, $timeline->body);
        self::assertSame(['queued', 'rescheduled', 'cancelled'], array_column($timeline->data()['data'], 'type'));
        self::assertStringContainsString('"detail":{}', $timeline->body, 'an empty detail is an object');

        $deleted = $this->http('DELETE', "$base/{$a['id']}", $admin);
        self::assertSame(200, $deleted->status);
        $this->assertMatchesResponseSchema('messages.delete', 200, $deleted->body);
        self::assertSame([$a['id']], array_column($this->http('GET', $base, $admin, query: ['state' => 'deleted'])->data()['data'], 'id'));
        $restored = $this->http('POST', "$base/{$a['id']}/restore", $admin);
        self::assertSame(200, $restored->status);
        $this->assertMatchesResponseSchema('messages.restore', 200, $restored->body);

        $this->http('DELETE', "$base/{$a['id']}", $admin);
        $preview = $this->http('POST', "$base/{$a['id']}/permanent-delete/preview", $admin);
        self::assertSame(200, $preview->status, $preview->body);
        $this->assertMatchesResponseSchema('messages.permanent_delete_preview', 200, $preview->body);
        self::assertSame(['delivery_attempt' => 0, 'delivery_event' => 3, 'webhook_delivery' => 0], array_column($preview->data()['will_delete'], 'count', 'type'));
        self::assertSame(['message_body' => 1], array_column($preview->data()['will_detach'], 'count', 'type'));
        self::assertSame('a@example.org', $preview->data()['resource']['name']);
        $gone = $this->http('DELETE', "$base/{$a['id']}/permanent", $admin, headers: ['Mailkern-Confirm' => $preview->data()['confirm_token']]);
        self::assertSame(204, $gone->status, $gone->body);
        $missing = $this->http('GET', "$base/{$a['id']}", $admin);
        self::assertSame(404, $missing->status);
        $this->assertMatchesResponseSchema('messages.get', 404, $missing->body);

        // The other recipient is sent by the worker, and its timeline shows the SES call.
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(1))->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(2));
        $this->runDelivery();
        $bTimeline = $this->http('GET', "$base/{$b['id']}/timeline", $admin);
        $this->assertMatchesResponseSchema('messages.timeline', 200, $bTimeline->body);
        self::assertSame(['queued', 'attempt_accepted', 'accepted'], array_column($bTimeline->data()['data'], 'type'));
        self::assertSame(RecordingSesClient::messageId(1), $bTimeline->data()['data'][1]['detail']['provider_message_id']);
        $bGot = $this->http('GET', "$base/{$b['id']}", $admin)->data();
        self::assertSame(['accepted', 1, RecordingSesClient::messageId(1)], [$bGot['state'], $bGot['attempts'], $bGot['provider_message_id']]);
    }

    public function testRefusalsAreProblemsWithTheFieldNamed(): void
    {
        $tenant = $this->tenant();
        $this->readyToSend($tenant);
        $admin = $this->key($tenant, Scope::ALL, 'Admin key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/messages";
        foreach ([
            'no recipients' => [['from' => 'news@news-published.example', 'subject' => 'x', 'text' => 'x'], '/to', 'required'],
            'unknown domain' => [['from' => 'news@elsewhere.example', 'to' => ['a@example.org'], 'subject' => 'x', 'text' => 'x'], '/from', 'not_found'],
            'cc is not offered' => [['from' => 'news@news-published.example', 'to' => ['a@example.org'], 'cc' => ['b@example.org'], 'subject' => 'x', 'text' => 'x'], '/cc', 'unknown_field'],
            'a tag of Mailkern' => [['from' => 'news@news-published.example', 'to' => ['a@example.org'], 'subject' => 'x', 'text' => 'x', 'tags' => ['mk_msg' => 'x']], '/tags/mk_msg', 'format'],
            'a tag that is not text' => [['from' => 'news@news-published.example', 'to' => ['a@example.org'], 'subject' => 'x', 'text' => 'x', 'tags' => ['a' => 1]], '/tags/a', 'type'],
        ] as $case => [$body, $pointer, $code]) {
            $response = $this->http('POST', $base, $admin, $body);
            self::assertSame(422, $response->status, "$case: " . $response->body);
            $this->assertMatchesResponseSchema('messages.send', 422, $response->body);
            self::assertSame([$pointer, $code], [$response->data()['errors'][0]['pointer'], $response->data()['errors'][0]['code']], $case);
        }
        $badKey = $this->http('POST', $base, $admin, ['from' => 'news@news-published.example', 'to' => ['a@example.org'], 'subject' => 'x', 'text' => 'x'], ['Idempotency-Key' => str_repeat('k', 256)]);
        self::assertSame([422, '/idempotency_key'], [$badKey->status, $badKey->data()['errors'][0]['pointer']]);
        $mismatch = $this->http('POST', "$base/mime", $admin, ['from' => 'news@news-published.example', 'to' => ['a@example.org'], 'raw' => "From: x@other.example\r\n\r\nx"]);
        self::assertSame([422, '/raw', 'from_mismatch'], [$mismatch->status, $mismatch->data()['errors'][0]['pointer'], $mismatch->data()['errors'][0]['code']]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM messages'));

        // A key without messages:write reads but cannot send; a key without messages:read sends but cannot read.
        $reader = $this->key($tenant, [Scope::MESSAGES_READ], 'Reader')['secret'];
        $refused = $this->http('POST', $base, $reader, ['from' => 'news@news-published.example', 'to' => ['a@example.org'], 'subject' => 'x', 'text' => 'x']);
        self::assertSame([403, 'missing_scope'], [$refused->status, $refused->data()['code']]);
        $sender = $this->key($tenant, [Scope::MESSAGES_WRITE], 'Sender')['secret'];
        $ok = $this->http('POST', $base, $sender, ['from' => 'news@news-published.example', 'to' => ['a@example.org'], 'subject' => 'x', 'text' => 'x']);
        self::assertSame(201, $ok->status, $ok->body);
        self::assertSame(403, $this->http('GET', $base, $sender)->status);
        self::assertSame(200, $this->http('GET', $base, $reader)->status);
    }
}
