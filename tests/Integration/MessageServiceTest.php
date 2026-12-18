<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Db\ListQuery;
use Mailkern\Messages\MessageRules;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Usage\UsageRecorder;

/**
 * Messages through MessageService: submitting (idempotency, suppression, domains, size, restricted keys), the
 * ledger it writes, and the full set of operations on a message with the delete rules of PLAN section 5.
 */
final class MessageServiceTest extends AppTestCase
{
    use SendingFixtures;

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
    }

    private function rows(string $table): int
    {
        return (int) $this->db->value("SELECT COUNT(*) FROM `$table`");
    }

    public function testTheSameIdempotencyKeyReturnsTheSameMessage(): void
    {
        $first = $this->sendAs($this->owner, $this->tenant, ['to' => ['a@example.org', 'b@example.org']], 'order-1');
        $this->tick();
        $again = $this->sendAs($this->owner, $this->tenant, ['to' => ['a@example.org', 'b@example.org']], 'order-1');
        self::assertTrue($first['created']);
        self::assertFalse($again['created']);
        self::assertSame($first['submission_id'], $again['submission_id']);
        self::assertSame(array_map(static fn ($m): string => $m->publicId, $first['messages']), array_map(static fn ($m): string => $m->publicId, $again['messages']));
        self::assertSame([1, 2, 2], [$this->rows('message_bodies'), $this->rows('messages'), (int) $this->db->value("SELECT COUNT(*) FROM jobs WHERE type = 'message.dispatch'")]);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'messages.submitted'"));

        // The same key for another request is refused, not silently answered with the first.
        $this->assertRefused(fn () => $this->sendAs($this->owner, $this->tenant, ['to' => ['a@example.org'], 'subject' => 'Different'], 'order-1'), 409, 'idempotency_conflict');
        // A raw submission with the key of a JSON one is another request too.
        $this->assertRefused(fn () => $this->services->messageService()->sendMime($this->owner, $this->tenant->publicId, ['from' => $this->setup['from'], 'to' => ['a@example.org'], 'raw' => "From: {$this->setup['from']}\r\n\r\nx"], 'order-1'), 409, 'idempotency_conflict');
        // Keys belong to the tenant: another tenant's same key is its own.
        $other = $this->tenant('Other');
        $this->readyToSend($other, 'other-published.example');
        $theirs = $this->services->messageService()->send($this->operatorActor(), $other->publicId, ['from' => 'news@other-published.example', 'to' => ['a@example.org'], 'subject' => 'Hello', 'text' => 'Hi'], 'order-1');
        self::assertTrue($theirs['created']);
        $this->assertRefused(fn () => $this->sendAs($this->owner, $this->tenant, [], 'with space'), 422, 'validation_failed');
        self::assertSame(255, MessageRules::IDEMPOTENCY_KEY_MAX);
    }

    public function testTheMessageRowAndItsJobCommitTogether(): void
    {
        // The job insert fails: the body, the messages, their events and the audit event roll back with it.
        $this->db->execute("CREATE TRIGGER mailkern_test_refuse_jobs BEFORE INSERT ON jobs FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'jobs refused by the test'");
        try {
            $this->sendAs($this->owner, $this->tenant, ['to' => ['a@example.org', 'b@example.org']]);
            self::fail('The send must fail when its job cannot be stored.');
        } catch (\PDOException $e) {
            self::assertStringContainsString('jobs refused by the test', $e->getMessage());
        } finally {
            $this->db->execute('DROP TRIGGER IF EXISTS mailkern_test_refuse_jobs');
        }
        self::assertSame([0, 0, 0, 0], [$this->rows('message_bodies'), $this->rows('messages'), $this->rows('delivery_events'), (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'messages.submitted'")]);

        $sent = $this->sendAs($this->owner, $this->tenant, ['to' => ['a@example.org', 'b@example.org']]);
        $jobs = $this->db->rows("SELECT payload, lane, tenant_id FROM jobs WHERE type = 'message.dispatch' ORDER BY id");
        self::assertSame(array_map(static fn ($m): int => $m->id, $sent['messages']), array_map(static fn (array $j): int => (int) json_decode((string) $j['payload'], true)['message_id'], $jobs));
        self::assertSame([['delivery', $this->tenant->id], ['delivery', $this->tenant->id]], array_map(static fn (array $j): array => [(string) $j['lane'], (int) $j['tenant_id']], $jobs));
    }

    public function testASuppressedAddressIsNotSentAndTheReasonIsRecorded(): void
    {
        $suppressions = $this->services->suppressionService();
        $suppressions->create($this->owner, $this->tenant->publicId, ['email' => 'gone@example.org', 'reason' => 'hard_bounced']);
        $suppressions->create($this->owner, $this->tenant->publicId, ['email' => 'Twice@Example.org', 'reason' => 'manual']);
        $sent = $this->sendAs($this->owner, $this->tenant, ['to' => ['gone@example.org', 'ok@example.org', 'twice@example.org']]);
        [$gone, $ok, $twice] = $sent['messages'];
        self::assertSame(['suppressed', 'suppressed:hard_bounced'], [$gone->state, $gone->reason]);
        self::assertSame(['queued', null], [$ok->state, $ok->reason]);
        self::assertSame(['suppressed', 'suppressed:manual'], [$twice->state, $twice->reason]);
        self::assertSame(['suppressed'], $this->eventTypes($gone->publicId));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM jobs WHERE type = 'message.dispatch'"), 'suppressed messages are never scheduled');
        $detail = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'messages.submitted'"), true);
        self::assertSame([3, 1, 2], [$detail['recipients'], $detail['queued'], $detail['suppressed']]);

        // Only the queued one goes out, and suppressed messages count no usage.
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(1));
        $this->runDelivery();
        self::assertSame(['ok@example.org'], array_map(static fn (array $c): string => $c['args']['Destination']['ToAddresses'][0], $this->aws->calls));
        self::assertSame(1, $this->services->usageRecorder()->count($this->tenant->id, UsageRecorder::ACCEPTED, '2026-12-03'));
        self::assertSame('suppressed', $this->messageRow($gone->publicId)['state']);
    }

    public function testSendingFromAnUnverifiedOrDeletedDomainIsRefused(): void
    {
        $this->assertRefused(fn () => $this->sendAs($this->owner, $this->tenant, ['from' => 'news@unknown.example']), 422, 'validation_failed');
        $notFound = $this->refusalCode(fn () => $this->sendAs($this->owner, $this->tenant, ['from' => 'news@unknown.example']));
        self::assertSame(['/from', 'not_found'], $notFound);

        // A domain whose records are not published yet stays pending.
        $this->services->useSesApis(RecordingSesClient::scripted());
        $this->services->useDnsResolver(FakeDnsResolver::scripted());
        $this->services->domainService()->create($this->owner, $this->tenant->publicId, ['domain' => 'pending.example', 'ses_connection_id' => $this->setup['connection']]);
        self::assertSame(['/from', 'domain_unverified'], $this->refusalCode(fn () => $this->sendAs($this->owner, $this->tenant, ['from' => 'news@pending.example'])));

        // A message queued before its domain is deleted is held, not sent and not failed; new sends are refused.
        $queued = $this->sendAs($this->owner, $this->tenant)['messages'][0]->publicId;
        $this->services->domainService()->delete($this->owner, $this->tenant->publicId, $this->setup['domain']);
        self::assertSame(['/from', 'domain_deleted'], $this->refusalCode(fn () => $this->sendAs($this->owner, $this->tenant)));
        $this->runDelivery();
        self::assertSame('queued', $this->messageRow($queued)['state']);
        self::assertStringContainsString('is deleted. Restore it, or cancel the message.', (string) $this->messageRow($queued)['last_error']);

        // Erasing the domain is blocked while the message may still go out; once cancelled, it is detached and keeps its from address.
        $preview = $this->services->domainService()->previewHardDelete($this->owner, $this->tenant->publicId, $this->setup['domain']);
        self::assertSame(['message' => 1], array_column($preview['blocked_by'], 'count', 'type'));
        $this->services->messageService()->cancel($this->owner, $this->tenant->publicId, $queued);
        $preview = $this->services->domainService()->previewHardDelete($this->owner, $this->tenant->publicId, $this->setup['domain']);
        self::assertSame([], $preview['blocked_by']);
        self::assertSame(1, array_column($preview['will_detach'], 'count', 'type')['message']);
        $this->services->domainService()->hardDelete($this->owner, $this->tenant->publicId, $this->setup['domain'], $preview['confirm_token']);
        $row = $this->messageRow($queued);
        self::assertSame([null, 'news@news-published.example', 'cancelled'], [$row['sending_domain_id'], $row['from_email'], $row['state']]);
        self::assertNull($this->services->messageService()->get($this->owner, $this->tenant->publicId, $queued)->sendingDomainPublicId);
    }

    public function testAMessageOverTheSizeLimitIsRefusedAtSubmit(): void
    {
        // 4 MB of text that quoted-printable makes three times larger, twice (the HTML and the text made from it).
        $html = '<p>' . str_repeat('é', 2 * 1024 * 1024) . '</p>';
        self::assertSame(['/html', 'too_large'], $this->refusalCode(fn () => $this->services->messageService()->send($this->owner, $this->tenant->publicId, ['from' => $this->setup['from'], 'to' => ['a@example.org'], 'subject' => 'Big', 'html' => $html])));
        $raw = "From: {$this->setup['from']}\r\n\r\n" . str_repeat('x', MessageRules::MAX_BYTES);
        self::assertSame(['/raw', 'too_large'], $this->refusalCode(fn () => $this->services->messageService()->sendMime($this->owner, $this->tenant->publicId, ['from' => $this->setup['from'], 'to' => ['a@example.org'], 'raw' => $raw])));
        self::assertSame([0, 0], [$this->rows('message_bodies'), $this->rows('messages')]);
    }

    public function testADomainRestrictedKeyCannotSendFromAnotherDomain(): void
    {
        $this->services->useSesApis(RecordingSesClient::scripted());
        $this->services->useDnsResolver(FakeDnsResolver::scripted());
        $other = $this->services->domainService()->create($this->owner, $this->tenant->publicId, ['domain' => 'other-published.example', 'ses_connection_id' => $this->setup['connection']]);
        $created = $this->services->apiKeyService()->create(Actor::system(), $this->tenant->publicId, ['name' => 'Newsletter only', 'scopes' => [Scope::MESSAGES_WRITE, Scope::MESSAGES_READ], 'domains' => [$this->setup['domain']]]);
        $key = $this->services->apiKeyAuthenticator()->authenticate($created['secret'], '10.0.0.2');

        $this->assertRefused(fn () => $this->sendAs($key, $this->tenant, ['from' => 'news@other-published.example']), 403, 'domain_not_allowed');
        self::assertSame('queued', $this->sendAs($key, $this->tenant)['messages'][0]->state);
        // An unrestricted key and a person send from either.
        self::assertSame('queued', $this->sendAs($this->owner, $this->tenant, ['from' => 'news@other-published.example'])['messages'][0]->state);
        $open = $this->key($this->tenant, [Scope::MESSAGES_WRITE], 'Every domain')['actor'];
        self::assertSame('queued', $this->sendAs($open, $this->tenant, ['from' => 'news@other-published.example'])['messages'][0]->state);
        self::assertSame($other->publicId, $this->services->messageService()->list($this->owner, $this->tenant->publicId, new ListQuery(), ['sending_domain_id' => $other->publicId])->items[0]->sendingDomainPublicId);
    }

    public function testUsageIsRecordedOncePerMessage(): void
    {
        $sent = $this->sendAs($this->owner, $this->tenant, ['to' => ['a@example.org', 'b@example.org']]);
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(1))->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(2));
        $this->runDelivery();
        $usage = $this->services->usageRecorder();
        self::assertSame(2, $usage->count($this->tenant->id, UsageRecorder::ACCEPTED, '2026-12-03'));
        // The same message counted again (a late duplicate acceptance): nothing changes.
        self::assertFalse($usage->record($this->tenant->id, UsageRecorder::ACCEPTED, 1, 'message', $sent['messages'][0]->publicId));
        self::assertSame(2, $usage->count($this->tenant->id, UsageRecorder::ACCEPTED, '2026-12-03'));
        self::assertSame(2, (int) $this->db->value('SELECT COUNT(*) FROM usage_subjects WHERE tenant_id = ?', [$this->tenant->id]));
        // The next day has its own row.
        $this->clock->advance('P1D');
        self::assertTrue($usage->record($this->tenant->id, UsageRecorder::ACCEPTED, 1, 'message', 'msg_SOMETHINGELSE'));
        self::assertSame([2, 1], [$usage->count($this->tenant->id, UsageRecorder::ACCEPTED, '2026-12-03'), $usage->count($this->tenant->id, UsageRecorder::ACCEPTED, '2026-12-04')]);
    }

    public function testAQueuedMessageCannotBeSoftDeletedUntilCancelled(): void
    {
        $service = $this->services->messageService();
        $id = $this->sendAs($this->owner, $this->tenant, ['scheduled_at' => '2026-12-04T09:00:00Z'])['messages'][0]->publicId;
        $this->assertRefused(fn () => $service->delete($this->owner, $this->tenant->publicId, $id), 409, 'in_flight');

        // While queued: tags and the schedule change, with the version.
        $updated = $service->update($this->owner, $this->tenant->publicId, $id, 1, ['tags' => ['campaign' => 'winter'], 'scheduled_at' => '2026-12-05T09:00:00Z']);
        self::assertSame([2, ['campaign' => 'winter'], '2026-12-05 09:00:00.000'], [$updated->version, $updated->tags, $updated->scheduledAt]);
        $this->assertRefused(fn () => $service->update($this->owner, $this->tenant->publicId, $id, 1, ['tags' => []]), 412, 'version_mismatch');
        $this->assertRefused(fn () => $service->update($this->owner, $this->tenant->publicId, $id, null, ['tags' => []]), 428, 'version_required');
        self::assertSame(['queued', 'rescheduled'], $this->eventTypes($id));

        $cancelled = $service->cancel($this->owner, $this->tenant->publicId, $id);
        self::assertSame(['cancelled', 3], [$cancelled->state, $cancelled->version]);
        self::assertSame('cancelled', $service->cancel($this->owner, $this->tenant->publicId, $id)->state, 'cancelling twice is harmless');
        $this->assertRefused(fn () => $service->update($this->owner, $this->tenant->publicId, $id, 3, ['tags' => []]), 409, 'not_queued');

        $deleted = $service->delete($this->owner, $this->tenant->publicId, $id);
        self::assertNotNull($deleted->deletedAt);
        self::assertSame([], $service->list($this->owner, $this->tenant->publicId, new ListQuery())->items);
        self::assertSame([$id], array_map(static fn ($m): string => $m->publicId, $service->list($this->owner, $this->tenant->publicId, new ListQuery(state: 'deleted'))->items));
        $this->assertRefused(fn () => $service->update($this->owner, $this->tenant->publicId, $id, 3, ['tags' => []]), 409, 'deleted');
        $restored = $service->restore($this->owner, $this->tenant->publicId, $id);
        self::assertNull($restored->deletedAt);
        $this->assertRefused(fn () => $service->restore($this->owner, $this->tenant->publicId, $id), 409, 'not_deleted');
        self::assertSame(['message.updated', 'message.cancelled', 'message.deleted', 'message.restored'], $this->db->column("SELECT action FROM audit_events WHERE target_type = 'message' ORDER BY id"));

        // The cancelled message's job finds nothing to send.
        $this->clock->advance('P3D');
        $this->runDelivery();
        self::assertSame([], $this->aws->calls);
    }

    public function testHardDeleteCascadesAttemptsEventsAndAnUnsharedBody(): void
    {
        $service = $this->services->messageService();
        $sent = $this->sendAs($this->owner, $this->tenant, ['to' => ['a@example.org', 'b@example.org']]);
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(1))->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(2));
        $this->runDelivery();
        [$a, $b] = array_map(static fn ($m): string => $m->publicId, $sent['messages']);

        $this->assertRefused(fn () => $service->previewHardDelete($this->owner, $this->tenant->publicId, $a), 409, 'not_deleted');
        $service->delete($this->owner, $this->tenant->publicId, $a);
        $preview = $service->previewHardDelete($this->owner, $this->tenant->publicId, $a);
        self::assertSame(['delivery_attempt' => 1, 'delivery_event' => 2, 'webhook_delivery' => 0], array_column($preview['will_delete'], 'count', 'type'));
        self::assertSame(['message_body' => 1], array_column($preview['will_detach'], 'count', 'type'), 'b still uses the body');
        $this->assertRefused(fn () => $service->hardDelete($this->owner, $this->tenant->publicId, $a, null), 428, 'confirmation_required');
        $service->hardDelete($this->owner, $this->tenant->publicId, $a, $preview['confirm_token']);
        self::assertSame([1, 1, 1, 2], [$this->rows('messages'), $this->rows('message_bodies'), $this->rows('delivery_attempts'), $this->rows('delivery_events')]);
        $this->assertRefused(fn () => $service->get($this->owner, $this->tenant->publicId, $a), 404, 'not_found');

        $service->delete($this->owner, $this->tenant->publicId, $b);
        $preview = $service->previewHardDelete($this->owner, $this->tenant->publicId, $b);
        self::assertSame(['delivery_attempt' => 1, 'delivery_event' => 2, 'webhook_delivery' => 0, 'message_body' => 1], array_column($preview['will_delete'], 'count', 'type'));
        $service->hardDelete($this->owner, $this->tenant->publicId, $b, $preview['confirm_token']);
        self::assertSame([0, 0, 0, 0], [$this->rows('messages'), $this->rows('message_bodies'), $this->rows('delivery_attempts'), $this->rows('delivery_events')]);
        $erased = $this->db->rows("SELECT target_public_id, detail FROM audit_events WHERE action = 'message.erased' ORDER BY id");
        self::assertSame([$a, $b], array_column($erased, 'target_public_id'));
        self::assertSame([false, true], array_map(static fn (array $r): bool => json_decode((string) $r['detail'], true)['body_erased'], $erased));
        self::assertStringNotContainsString('example.org', implode(' ', array_column($erased, 'detail')), 'the audit keeps the ids, not the addresses');
        self::assertSame(2, $this->services->usageRecorder()->count($this->tenant->id, UsageRecorder::ACCEPTED, '2026-12-03'), 'usage outlives the messages it counted');
    }

    public function testTheTenantCascadesItsMessagesAndIsBlockedWhileOneIsBeingSent(): void
    {
        $sent = $this->sendAs($this->owner, $this->tenant, ['to' => ['a@example.org']]);
        $operator = $this->operatorActor();
        $tenants = $this->services->tenantService();
        $tenants->delete($operator, $this->tenant->publicId);
        $this->db->execute("UPDATE messages SET state = 'sending' WHERE public_id = ?", [$sent['messages'][0]->publicId]);
        $preview = $tenants->previewHardDelete($operator, $this->tenant->publicId);
        self::assertSame(['message' => 1], array_column($preview['blocked_by'], 'count', 'type'));
        $this->db->execute("UPDATE messages SET state = 'accepted' WHERE public_id = ?", [$sent['messages'][0]->publicId]);
        $preview = $tenants->previewHardDelete($operator, $this->tenant->publicId);
        $counts = array_column($preview['will_delete'], 'count', 'type');
        self::assertSame([1, 1, 0, 1], [$counts['message'], $counts['message_body'], $counts['delivery_attempt'], $counts['delivery_event']]);
        $tenants->hardDelete($operator, $this->tenant->publicId, $preview['confirm_token']);
        self::assertSame([0, 0, 0], [$this->rows('messages'), $this->rows('message_bodies'), $this->rows('delivery_events')]);
        // Refused sends: a deleted tenant (as for a suspended one, sending_blocked) never queues.
    }

    public function testRolesAndScopes(): void
    {
        $service = $this->services->messageService();
        $id = $this->sendAs($this->owner, $this->tenant)['messages'][0]->publicId;
        $member = $this->actorFor($this->member($this->tenant, 'member'));
        $viewer = $this->actorFor($this->member($this->tenant, 'viewer'));
        self::assertSame('queued', $this->sendAs($member, $this->tenant, ['to' => ['m@example.org']])['messages'][0]->state, 'members send');
        $service->cancel($member, $this->tenant->publicId, $id);
        $this->assertRefused(fn () => $service->delete($member, $this->tenant->publicId, $id), 403, 'missing_scope');
        self::assertSame($id, $service->get($viewer, $this->tenant->publicId, $id)->publicId, 'viewers read');
        self::assertCount(2, $service->timeline($viewer, $this->tenant->publicId, $id));
        $this->assertRefused(fn () => $this->sendAs($viewer, $this->tenant), 403, 'missing_scope');
        $this->assertRefused(fn () => $service->cancel($viewer, $this->tenant->publicId, $id), 403, 'missing_scope');

        // A suspended tenant cannot submit.
        $this->services->tenantService()->update($this->operatorActor(), $this->tenant->publicId, 1, ['status' => 'suspended']);
        $this->assertRefused(fn () => $this->sendAs($this->owner, $this->tenant), 409, 'sending_blocked');
    }

    public function testListFiltersAndSearch(): void
    {
        $service = $this->services->messageService();
        $first = $this->sendAs($this->owner, $this->tenant, ['to' => ['a@example.org', 'b@example.org'], 'subject' => 'Winter sale']);
        $this->tick();
        $second = $this->sendAs($this->owner, $this->tenant, ['to' => ['A@Example.org'], 'subject' => 'Receipt']);
        $service->cancel($this->owner, $this->tenant->publicId, $second['messages'][0]->publicId);
        $ids = static fn ($page): array => array_map(static fn ($m): string => $m->publicId, $page->items);
        $all = $service->list($this->owner, $this->tenant->publicId, new ListQuery());
        self::assertSame($second['messages'][0]->publicId, $ids($all)[0], 'newest first');
        self::assertEqualsCanonicalizing([$first['messages'][0]->publicId, $first['messages'][1]->publicId], array_slice($ids($all), 1), 'the recipients of one submission share its time');
        self::assertCount(2, $service->list($this->owner, $this->tenant->publicId, new ListQuery(), ['to' => 'a@EXAMPLE.org'])->items, 'to matches the canonical address');
        self::assertSame([$second['messages'][0]->publicId], $ids($service->list($this->owner, $this->tenant->publicId, new ListQuery(), ['state' => 'cancelled'])));
        self::assertCount(2, $service->list($this->owner, $this->tenant->publicId, new ListQuery(), ['submission_id' => $first['submission_id']])->items);
        self::assertCount(2, $service->list($this->owner, $this->tenant->publicId, new ListQuery(search: 'winter'))->items);
        self::assertCount(2, $service->list($this->owner, $this->tenant->publicId, new ListQuery(search: $first['submission_id']))->items);
        $this->assertRefused(fn () => $service->list($this->owner, $this->tenant->publicId, new ListQuery(), ['state' => 'lost']), 422, 'validation_failed');
        $this->assertRefused(fn () => $service->list($this->owner, $this->tenant->publicId, new ListQuery(), ['to' => 'nobody']), 422, 'validation_failed');
        self::assertSame('a@example.org', $all->items[0]->toEmail, 'the recipient is decrypted for the list');
        self::assertNotSame('a@example.org', (string) $this->db->value('SELECT to_email_encrypted FROM messages LIMIT 1'), 'and stored encrypted');
    }

    /** @return array{0: string, 1: string} the pointer and code of a refused request's first error */
    private function refusalCode(callable $fn): array
    {
        try {
            $fn();
        } catch (\Mailkern\Kernel\Failure $f) {
            return [(string) ($f->extra['errors'][0]['pointer'] ?? ''), (string) ($f->extra['errors'][0]['code'] ?? $f->errorCode)];
        }
        self::fail('Expected a refusal.');
    }
}
