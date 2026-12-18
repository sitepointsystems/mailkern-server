<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Fakes\FakeSns;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FeedbackFixtures;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * The SNS feedback endpoint and /v1/raw-events over HTTP: SNS's answers against their schemas, the neutral
 * refusal, and the raw events only operators read and replay (no edit, no delete).
 */
final class RawEventApiTest extends AppTestCase
{
    use SendingFixtures;
    use FeedbackFixtures;

    public function testSnsGetsAnOutcomeOrTheNeutralRefusalOverHttp(): void
    {
        $tenant = $this->tenant();
        $setup = $this->readyToSend($tenant);
        $this->useFakeSns();
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $sent = $this->sendOne($owner, $tenant, 'reader@example.org');
        $token = $this->tokenOf($setup['connection_id']);
        $topic = $this->topicOf($setup['connection_id']);

        $bounce = $this->postFeedback($token, $this->sns->notification($topic, FakeSns::sesEvent('Bounce', $sent['ses_id'], $sent['id'], 'reader@example.org')));
        self::assertSame(200, $bounce->status, $bounce->body);
        $this->assertMatchesResponseSchema('feedback.ses', 200, $bounce->body);
        self::assertSame('processed', $bounce->data()['outcome']);

        $again = $this->postFeedback($token, $this->sns->notification($topic, FakeSns::sesEvent('Bounce', $sent['ses_id'], $sent['id'], 'reader@example.org'), (string) $this->db->value('SELECT sns_message_id FROM provider_raw_events')));
        self::assertSame([200, 'duplicate'], [$again->status, $again->data()['outcome']]);

        $before = $this->rawEventCount();
        foreach ([
            'unknown token' => [str_repeat('0', 40), $this->sns->notification($topic, FakeSns::sesEvent('Delivery', $sent['ses_id'], $sent['id'], 'reader@example.org'))],
            'not SNS' => [$token, '{"hello":"world"}'],
            'not JSON' => [$token, 'hello'],
            'foreign topic' => [$token, $this->sns->notification('arn:aws:sns:eu-west-1:123456789012:mailkern-other', FakeSns::sesEvent('Delivery', $sent['ses_id'], $sent['id'], 'reader@example.org'))],
        ] as $case => [$t, $message]) {
            $refused = $this->postFeedback($t, $message);
            self::assertSame([403, 'not_accepted'], [$refused->status, $refused->data()['code'] ?? null], $case);
            $this->assertMatchesResponseSchema('feedback.ses', 403, $refused->body);
        }
        self::assertSame($before, $this->rawEventCount(), 'refusals are stored nowhere');

        $tooLarge = $this->postFeedback($token, str_repeat('x', 1048577));
        self::assertSame([413, 'too_large'], [$tooLarge->status, $tooLarge->data()['code']]);
        $this->assertMatchesResponseSchema('feedback.ses', 413, $tooLarge->body);
    }

    public function testOnlyOperatorsCanReadAndReplayRawEvents(): void
    {
        $tenant = $this->tenant();
        $setup = $this->readyToSend($tenant);
        $this->useFakeSns();
        $ownerUser = $this->member($tenant, 'owner', 'owner@example.com');
        $owner = $this->actorFor($ownerUser);
        $sent = $this->sendOne($owner, $tenant, 'reader@example.org');
        self::assertSame('processed', $this->feedback($setup['connection_id'], FakeSns::sesEvent('Delivery', $sent['ses_id'], $sent['id'], 'reader@example.org'))['outcome']);
        $this->tick();
        self::assertSame('unmatched', $this->feedback($setup['connection_id'], FakeSns::sesEvent('Delivery', 'mailkern-unknown-ses-id', null, 'other@example.org'))['outcome']);

        // Nobody but an operator: no caller, a key with every scope, the tenant's owner.
        self::assertSame(401, $this->http('GET', '/v1/raw-events')->status);
        $key = $this->key($tenant, Scope::ALL)['secret'];
        self::assertSame(403, $this->http('GET', '/v1/raw-events', $key)->status);
        $ownerSession = $this->signIn($ownerUser);
        foreach (['GET /v1/raw-events', 'GET /v1/raw-events/raw_00000000000000000000000000', 'POST /v1/raw-events/raw_00000000000000000000000000/replay'] as $route) {
            [$method, $path] = explode(' ', $route);
            self::assertSame(403, $this->httpAs($ownerSession, $method, $path)->status, $route);
            self::assertSame(403, $this->http($method, $path, $key)->status, $route);
        }

        $op = $this->operatorSession();
        $list = $this->httpAs($op, 'GET', '/v1/raw-events');
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatchesResponseSchema('raw_events.list', 200, $list->body);
        self::assertSame(['unmatched', 'processed'], array_column($list->data()['data'], 'state'), 'newest first');
        self::assertArrayNotHasKey('payload', $list->data()['data'][0], 'the list leaves the payload out');
        [$unmatched, $processed] = $list->data()['data'];
        self::assertSame([$tenant->publicId, $setup['connection'], 'Delivery', $sent['ses_id']], [$processed['tenant_id'], $processed['ses_connection_id'], $processed['event_type'], $processed['provider_message_id']]);

        self::assertSame([$unmatched['id']], array_column($this->httpAs($op, 'GET', '/v1/raw-events', query: ['state' => 'unmatched'])->data()['data'], 'id'));
        self::assertSame([$processed['id']], array_column($this->httpAs($op, 'GET', '/v1/raw-events', query: ['q' => $sent['ses_id']])->data()['data'], 'id'));
        self::assertSame([$processed['id']], array_column($this->httpAs($op, 'GET', '/v1/raw-events', query: ['q' => $processed['sns_message_id']])->data()['data'], 'id'));
        self::assertCount(2, $this->httpAs($op, 'GET', '/v1/raw-events', query: ['tenant' => $tenant->publicId, 'ses_connection_id' => $setup['connection']])->data()['data']);
        self::assertSame([], $this->httpAs($op, 'GET', '/v1/raw-events', query: ['tenant' => $this->tenant('Other')->publicId])->data()['data']);
        $page = $this->httpAs($op, 'GET', '/v1/raw-events', query: ['limit' => '1']);
        self::assertSame([$processed['id']], array_column($this->httpAs($op, 'GET', '/v1/raw-events', query: ['limit' => '1', 'cursor' => $page->data()['next_cursor']])->data()['data'], 'id'));

        $badState = $this->httpAs($op, 'GET', '/v1/raw-events', query: ['state' => 'edited']);
        self::assertSame([422, '/state'], [$badState->status, $badState->data()['errors'][0]['pointer'] ?? null], $badState->body);
        $this->assertMatchesResponseSchema('raw_events.list', 422, $badState->body);
        foreach (['tenant' => 'tnt_00000000000000000000000000', 'ses_connection_id' => 'conn_00000000000000000000000000'] as $name => $value) {
            $unknown = $this->httpAs($op, 'GET', '/v1/raw-events', query: [$name => $value]);
            self::assertSame(404, $unknown->status, $name);
            $this->assertMatchesResponseSchema('raw_events.list', 404, $unknown->body);
        }

        $got = $this->httpAs($op, 'GET', '/v1/raw-events/' . $processed['id']);
        self::assertSame(200, $got->status, $got->body);
        $this->assertMatchesResponseSchema('raw_events.get', 200, $got->body);
        self::assertSame('Delivery', json_decode(json_decode($got->data()['payload'], true)['Message'], true)['eventType'], 'the body as SNS sent it');
        self::assertFalse($got->data()['replayable']);
        $missing = $this->httpAs($op, 'GET', '/v1/raw-events/raw_00000000000000000000000000');
        self::assertSame(404, $missing->status);
        $this->assertMatchesResponseSchema('raw_events.get', 404, $missing->body);

        $notReplayable = $this->httpAs($op, 'POST', '/v1/raw-events/' . $processed['id'] . '/replay');
        self::assertSame([409, 'not_replayable'], [$notReplayable->status, $notReplayable->data()['code']]);
        $this->assertMatchesResponseSchema('raw_events.replay', 409, $notReplayable->body);
        $replayed = $this->httpAs($op, 'POST', '/v1/raw-events/' . $unmatched['id'] . '/replay');
        self::assertSame(200, $replayed->status, $replayed->body);
        $this->assertMatchesResponseSchema('raw_events.replay', 200, $replayed->body);
        self::assertSame(['unmatched', 1], [$replayed->data()['state'], $replayed->data()['replays']]);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'raw_event.replayed'"));

        // Append-only: nothing edits or deletes a raw event.
        foreach (['PATCH', 'PUT', 'DELETE'] as $method) {
            self::assertContains($this->httpAs($op, $method, '/v1/raw-events/' . $processed['id'], $method === 'DELETE' ? null : ['state' => 'processed'], ['If-Match' => '"v1"'])->status, [404, 405], $method);
        }
        self::assertSame(2, $this->rawEventCount());
    }
}
