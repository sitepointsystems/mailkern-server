<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\SendingPolicy;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Usage\UsageRecorder;

/**
 * The tenant's daily message limit (docs/PLAN.md slice 10), enforced by Tenancy\SendingPolicy where the
 * dispatcher hands a message to SES: over the limit a message is held, queued with the reason on it and in
 * its timeline, and goes out once the limit allows. Submitting is never refused for it and nothing is dropped.
 */
final class SendingPolicyTest extends AppTestCase
{
    use SendingFixtures;

    private Tenant $tenant;
    private Actor $owner;
    private Actor $operator;
    private int $sesIds = 0;

    protected function setUp(): void
    {
        parent::setUp();
        $this->tenant = $this->tenant();
        $this->owner = $this->actorFor($this->member($this->tenant, 'owner', 'owner@example.com'));
        $this->operator = $this->operatorActor();
        $this->readyToSend($this->tenant);
    }

    private function limitTo(?int $limit): void
    {
        $current = $this->services->tenantService()->get($this->operator, $this->tenant->publicId);
        $this->services->tenantService()->update($this->operator, $this->tenant->publicId, $current->version, ['limits' => ['daily_messages' => $limit]]);
    }

    private function queue(string $to): string
    {
        $this->tick();
        return $this->sendAs($this->owner, $this->tenant, ['to' => [$to]])['messages'][0]->publicId;
    }

    /** Dispatches the message; $toSes: whether SES is expected to be called (and accepts). @return array<string, mixed> */
    private function dispatch(string $id, bool $toSes): array
    {
        if ($toSes) {
            $this->aws->expect(SesApi::SES, 'SendEmail', ['MessageId' => RecordingSesClient::messageId(2000 + ++$this->sesIds)]);
        }
        return $this->services->dispatcher()->dispatch($this->messageId($id), 'mailkern-test-worker');
    }

    public function testATenantOverItsDailyLimitIsDeferredWithAVisibleReason(): void
    {
        $this->limitTo(2);
        $first = $this->queue('one@example.org');
        $second = $this->queue('two@example.org');
        $third = $this->queue('three@example.org');
        self::assertSame('queued', $this->messageRow($third)['state'], 'submitting is never refused for the limit');

        $this->dispatch($first, true);
        $this->dispatch($second, true);
        $outcome = $this->dispatch($third, false);

        // Held, not dropped: queued, the reason on the message and in its timeline, SES never called.
        self::assertSame('deferred', $outcome['outcome']);
        $row = $this->messageRow($third);
        self::assertSame('queued', $row['state']);
        self::assertNull($row['reason']);
        self::assertStringStartsWith(SendingPolicy::DAILY_LIMIT_HELD, (string) $row['last_error']);
        self::assertStringContainsString('(2 of 2 messages today, UTC)', (string) $row['last_error']);
        self::assertSame(0, (int) $row['attempts'], 'a hold is not an attempt');
        self::assertSame(['queued', 'held'], $this->eventTypes($third));
        self::assertSame(['accepted', 'accepted'], [$this->messageRow($first)['state'], $this->messageRow($second)['state']]);
        self::assertSame(2, $this->services->usageRecorder()->count($this->tenant->id, UsageRecorder::ACCEPTED, '2026-12-03'));

        // Visible through the API, to the tenant itself, and in the usage report.
        $key = $this->key($this->tenant);
        $api = $this->call($key['actor'], 'messages.get', ['tenant' => $this->tenant->publicId, 'message' => $third]);
        self::assertSame(200, $api->status);
        self::assertSame(['queued', (string) $row['last_error']], [$api->body['state'], $api->body['last_error']]);
        $usage = $this->call($key['actor'], 'usage.list');
        self::assertSame(['day' => '2026-12-03', 'messages_accepted' => 2, 'messages_in_flight' => 0, 'messages_counted' => 2, 'daily_messages_limit' => 2, 'remaining' => 0, 'held_by_limit' => 1], $usage->body['today']);

        // The recheck before the limit moves holds again, as one event, not one per check.
        $this->clock->advance('PT16M');
        $this->dispatch($third, false);
        self::assertSame(['queued', 'held'], $this->eventTypes($third));

        // Raised: the next check sends it.
        $this->limitTo(3);
        $this->clock->advance('PT16M');
        self::assertSame('accepted', $this->dispatch($third, true)['outcome']);
        self::assertSame('accepted', $this->messageRow($third)['state']);
        self::assertSame(3, $this->services->usageRecorder()->count($this->tenant->id, UsageRecorder::ACCEPTED, '2026-12-03'));

        // Reached again: held today, sent from 00:00 UTC the next day.
        $fourth = $this->queue('four@example.org');
        $this->dispatch($fourth, false);
        self::assertStringContainsString('(3 of 3 messages today, UTC)', (string) $this->messageRow($fourth)['last_error']);
        $this->clock->set(new \DateTimeImmutable('2026-12-04 00:00:30', new \DateTimeZone('UTC')));
        self::assertSame('accepted', $this->dispatch($fourth, true)['outcome']);
        self::assertSame(1, $this->services->usageRecorder()->count($this->tenant->id, UsageRecorder::ACCEPTED, '2026-12-04'));

        // No limit: nothing is held.
        $this->limitTo(null);
        $fifth = $this->queue('five@example.org');
        self::assertSame('accepted', $this->dispatch($fifth, true)['outcome']);
        self::assertSame(5, (int) $this->db->value("SELECT COUNT(*) FROM messages WHERE tenant_id = ? AND state = 'accepted'", [$this->tenant->id]), 'every message went out; none was dropped');
    }

    public function testMessagesInFlightCountAgainstTheLimit(): void
    {
        $this->limitTo(1);
        $first = $this->queue('one@example.org');
        $second = $this->queue('two@example.org');
        // The first was handed to SES and the answer is not known yet (a worker mid-call, or a timeout).
        $this->db->execute("UPDATE messages SET state = 'sending' WHERE public_id = ?", [$first]);

        $this->dispatch($second, false);
        self::assertStringContainsString('(1 of 1 messages today, UTC)', (string) $this->messageRow($second)['last_error']);
        self::assertSame('queued', $this->messageRow($second)['state']);
    }

    public function testAnotherTenantsUseDoesNotCount(): void
    {
        $other = $this->tenant('Other');
        $this->services->usageRecorder()->increment($other->id, UsageRecorder::ACCEPTED, 50);
        $this->limitTo(1);
        $id = $this->queue('one@example.org');
        self::assertSame('accepted', $this->dispatch($id, true)['outcome']);
    }

    /** A parent's limit covers itself and its children together (slice 12); a child's own limit covers the child. */
    public function testAParentsLimitCoversItsChildrenAndAChildsLimitCoversItself(): void
    {
        $child = $this->services->tenantService()->createChild($this->operator, $this->tenant->publicId, ['name' => 'Customer One', 'limits' => ['daily_messages' => 1]]);
        $this->readyToSend($child, 'child-published.example');
        $fromChild = function (string $to) use ($child): string {
            $this->tick();
            return $this->sendAs($this->operator, $child, ['from' => 'news@child-published.example', 'to' => [$to]])['messages'][0]->publicId;
        };
        $this->limitTo(2);

        // The child's own limit: its second message waits, with its own numbers.
        $c1 = $fromChild('c1@example.org');
        $c2 = $fromChild('c2@example.org');
        $this->dispatch($c1, true);
        $this->dispatch($c2, false);
        self::assertStringContainsString('(1 of 1 messages today, UTC)', (string) $this->messageRow($c2)['last_error']);

        // The parent's limit counts the child's message: one more from the parent, then the parent waits too.
        $p1 = $this->queue('p1@example.org');
        $p2 = $this->queue('p2@example.org');
        $this->dispatch($p1, true);
        $this->dispatch($p2, false);
        self::assertStringContainsString('(2 of 2 messages today, UTC)', (string) $this->messageRow($p2)['last_error']);

        // With its own limit raised, the child is still held by the parent's: the reason holds no numbers of the parent.
        $this->services->tenantService()->updateChild($this->operator, $this->tenant->publicId, $child->publicId, $this->services->tenantService()->get($this->operator, $child->publicId)->version, ['limits' => ['daily_messages' => null]]);
        $this->clock->advance('PT16M');
        $this->dispatch($c2, false);
        $reason = (string) $this->messageRow($c2)['last_error'];
        self::assertStringStartsWith(SendingPolicy::DAILY_LIMIT_HELD . '. It is sent from 00:00 UTC', $reason);
        self::assertDoesNotMatchRegularExpression('/\d+ of \d+/', $reason);
        $usage = $this->services->usageService()->today($this->services->tenantService()->get($this->operator, $this->tenant->publicId));
        self::assertSame([1, 2, 0], [$usage['messages_accepted'], $usage['messages_counted'], $usage['remaining']]);

        // The parent's limit raised: the child's message goes.
        $this->limitTo(3);
        $this->clock->advance('PT16M');
        self::assertSame('accepted', $this->dispatch($c2, true)['outcome']);
    }

    public function testAChildOfASuspendedParentHoldsItsMail(): void
    {
        $child = $this->services->tenantService()->createChild($this->operator, $this->tenant->publicId, ['name' => 'Customer One']);
        $this->readyToSend($child, 'child-published.example');
        $this->tick();
        $id = $this->sendAs($this->operator, $child, ['from' => 'news@child-published.example'])['messages'][0]->publicId;
        $current = $this->services->tenantService()->get($this->operator, $this->tenant->publicId);
        $this->services->tenantService()->update($this->operator, $this->tenant->publicId, $current->version, ['status' => 'suspended']);

        self::assertNotSame('accepted', $this->dispatch($id, false)['outcome']);
        self::assertSame('queued', $this->messageRow($id)['state'], 'held, not dropped');

        $current = $this->services->tenantService()->get($this->operator, $this->tenant->publicId);
        $this->services->tenantService()->update($this->operator, $this->tenant->publicId, $current->version, ['status' => 'active']);
        $this->clock->advance('PT16M');
        self::assertSame('accepted', $this->dispatch($id, true)['outcome']);
    }
}
