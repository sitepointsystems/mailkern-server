<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Domains\Domain;
use Mailkern\Domains\DnsRecord;
use Mailkern\Jobs\Tasks\DomainRefreshTask;
use Mailkern\Kernel\Logger;
use Mailkern\SesConnections\SesConnection;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Sending domains through their service, against the real database, a recorded AWS and a fake DNS: the
 * first check, the records, roles, update, soft delete and restore, hard delete with its cascade and
 * detach, the parent rules, the scheduled check and what happens while SES or DNS does not answer.
 */
final class DomainServiceTest extends AppTestCase
{
    private RecordingSesClient $aws;
    private FakeDnsResolver $dns;
    private Tenant $tenant;
    private Actor $owner;

    protected function setUp(): void
    {
        parent::setUp();
        $this->aws = new RecordingSesClient();
        $this->dns = new FakeDnsResolver();
        $this->services->useSesApis($this->aws);
        $this->services->useDnsResolver($this->dns);
        $this->tenant = $this->tenant();
        $this->owner = $this->actorFor($this->member($this->tenant, 'owner', 'owner@example.com'));
    }

    protected function tearDown(): void
    {
        self::assertSame([], $this->aws->pending(), 'Every expected AWS call was made.');
        parent::tearDown();
    }

    /** A connection whose key AWS accepted. */
    private function connection(string $name = 'Production', string $region = 'eu-west-1', ?Tenant $tenant = null, ?Actor $as = null): SesConnection
    {
        $this->aws->expectWorkingKey('444455556666');
        $this->tick();
        return $this->services->sesConnectionService()->create($as ?? $this->owner, ($tenant ?? $this->tenant)->publicId, ['name' => $name, 'region' => $region, 'access_key_id' => 'AKIAIOSFODNN7EXAMPLE', 'secret_access_key' => 'a-secret-access-key-value-0001']);
    }

    /** @param array<string, mixed> $input */
    private function create(SesConnection $connection, string $domain = 'example.com', array $input = []): Domain
    {
        $this->tick();
        return $this->services->domainService()->create($this->owner, $this->tenant->publicId, $input + ['domain' => $domain, 'ses_connection_id' => $connection->publicId]);
    }

    /** @return array<string, DnsRecord> by purpose and name */
    private function records(Domain $domain): array
    {
        $byKey = [];
        foreach ($this->services->domainService()->records($domain) as $record) {
            $byKey[$record->purpose . ' ' . $record->name] = $record;
        }
        return $byKey;
    }

    private function check(Domain $domain): Domain
    {
        return $this->services->domainService()->check($this->owner, $this->tenant->publicId, $domain->publicId);
    }

    public function testCreateMakesTheIdentityAndAnswersWithTheRecordsToPublish(): void
    {
        $connection = $this->connection();
        $this->aws->calls = [];
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->create($connection);

        self::assertSame(['sesv2:CreateEmailIdentity', 'sesv2:GetEmailIdentity', 'sesv2:PutEmailIdentityMailFromAttributes'], $this->aws->operations());
        self::assertSame(['EmailIdentity' => 'example.com', 'BehaviorOnMxFailure' => 'USE_DEFAULT_VALUE', 'MailFromDomain' => 'mail.example.com'], $this->aws->calls[2]['args']);
        self::assertSame(['verifying', 'pending', 'mail.example.com', 'pending', 'eu-west-1'], [$domain->state, $domain->dkimStatus, $domain->mailFromDomain, $domain->mailFromStatus, $domain->identityRegion]);
        self::assertStringContainsString('3 DKIM records are not found', $domain->stateReason);
        self::assertNotNull($domain->identityCreatedAt);
        self::assertNotNull($domain->lastCheckedAt);
        self::assertSame(RecordingSesClient::dkimTokens('example.com'), $domain->dkimTokens);

        $records = $this->services->domainService()->records($domain);
        self::assertSame(['dkim', 'dkim', 'dkim', 'mail_from_mx', 'mail_from_spf', 'dmarc'], array_map(static fn (DnsRecord $r): string => $r->purpose, $records));
        self::assertSame(['missing'], array_values(array_unique(array_map(static fn (DnsRecord $r): string => $r->status, $records))), 'Looked up, not found.');
        self::assertStringStartsWith('dns_', $records[0]->publicId);
        self::assertSame(6, count($this->dns->lookups));
        self::assertSame(['domain.created', 'domain.checked'], $this->db->column("SELECT action FROM audit_events WHERE target_type = 'domain' ORDER BY id"));
    }

    public function testAConnectionWithoutAWorkingKeyLeavesTheDomainPendingAndAsksNoAws(): void
    {
        $this->tick();
        $keyless = $this->services->sesConnectionService()->create($this->owner, $this->tenant->publicId, ['region' => 'eu-west-1']);
        $domain = $this->create($keyless);
        self::assertSame([], $this->aws->operations());
        self::assertSame('pending', $domain->state);
        self::assertStringContainsString('no working key', $domain->stateReason);
        self::assertSame(['mail_from_mx', 'mail_from_spf', 'dmarc'], array_map(static fn (DnsRecord $r): string => $r->purpose, $this->services->domainService()->records($domain)), 'What does not need SES can be published already.');
    }

    public function testSesRefusingTheIdentityKeepsItPendingWithTheReason(): void
    {
        $connection = $this->connection();
        $this->aws->expect(SesApi::SES, 'CreateEmailIdentity', RecordingSesClient::error('AccessDeniedException', 403, 'not allowed'));
        $domain = $this->create($connection);
        self::assertSame('pending', $domain->state);
        self::assertStringContainsString('ses:CreateEmailIdentity', $domain->stateReason);
        self::assertSame($domain->stateReason, $domain->identityError);
        self::assertNull($domain->identityCreatedAt);

        $this->aws->expectNewIdentity('example.com');
        $again = $this->check($domain);
        self::assertSame(['verifying', null], [$again->state, $again->identityError], 'Fixed in IAM: the next check creates it.');
    }

    public function testAnAwsOutageKeepsWhatIsKnownAndSaysWhy(): void
    {
        $connection = $this->connection();
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->create($connection);
        $this->aws->expect(SesApi::SES, 'GetEmailIdentity', RecordingSesClient::error('', 0, 'timeout', true));
        $checked = $this->check($domain);
        self::assertSame(['verifying', 'pending', null], [$checked->state, $checked->dkimStatus, $checked->identityError]);
        self::assertSame('AWS could not be reached. Try again in a minute.', $checked->lastError);
        self::assertCount(6, $this->records($checked), 'The records stay.');
    }

    public function testADnsLookupWithoutAnswerKeepsTheRecordsLastStatus(): void
    {
        $connection = $this->connection();
        $this->dns->publishDomain('example.com');
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->create($connection);
        $dmarc = '_dmarc.example.com';
        self::assertSame('found', $this->records($domain)["dmarc $dmarc"]->status);

        $this->dns->fail($dmarc, 'TXT');
        $this->aws->expect(SesApi::SES, 'GetEmailIdentity', RecordingSesClient::identity('example.com', 'PENDING', null, 'mail.example.com'));
        $checked = $this->check($domain);
        self::assertSame('found', $this->records($checked)["dmarc $dmarc"]->status, 'Nothing is known, so nothing changes.');
        self::assertStringContainsString("TXT $dmarc got no answer", (string) $checked->lastError);
    }

    public function testAnIdentityDeletedInTheSesConsoleIsCreatedAgain(): void
    {
        $connection = $this->connection();
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->create($connection);
        $this->aws->expect(SesApi::SES, 'GetEmailIdentity', RecordingSesClient::error('NotFoundException', 404));
        $this->aws->expect(SesApi::SES, 'CreateEmailIdentity', []);
        $this->aws->expect(SesApi::SES, 'GetEmailIdentity', RecordingSesClient::identity('example.com', 'PENDING', ['newtoken0000000000000000000000a1', 'newtoken0000000000000000000000a2', 'newtoken0000000000000000000000a3']));
        $this->aws->expect(SesApi::SES, 'PutEmailIdentityMailFromAttributes', []);
        $checked = $this->check($domain);
        $names = array_map(static fn (DnsRecord $r): string => $r->name, array_values(array_filter($this->services->domainService()->records($checked), static fn (DnsRecord $r): bool => $r->purpose === 'dkim')));
        self::assertSame(['newtoken0000000000000000000000a1._domainkey.example.com', 'newtoken0000000000000000000000a2._domainkey.example.com', 'newtoken0000000000000000000000a3._domainkey.example.com'], $names, 'New keys, new records; the old ones are gone.');
    }

    public function testACheckResultIsDroppedWhenSomeoneChangedTheDomainMeanwhile(): void
    {
        $connection = $this->connection();
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->create($connection);
        $this->aws->expect(SesApi::SES, 'GetEmailIdentity', function () use ($domain): array {
            $this->db->execute('UPDATE sending_domains SET version = version + 1 WHERE id = ?', [$domain->id]);
            return RecordingSesClient::identity('example.com', 'SUCCESS', null, 'mail.example.com', 'SUCCESS');
        });
        $checked = $this->check($domain);
        self::assertSame(['pending', $domain->lastCheckedAt], [$checked->dkimStatus, $checked->lastCheckedAt], 'Their change wins; the check stored nothing.');
    }

    public function testUnknownForeignAndDeletedConnectionsAreRefused(): void
    {
        $connection = $this->connection();
        $other = $this->tenant('Other');
        $otherOwner = $this->actorFor($this->member($other, 'owner', 'other-owner@example.com'));
        $foreign = $this->connection('Theirs', 'eu-west-1', $other, $otherOwner);
        $service = $this->services->domainService();

        $refused = $this->assertRefused(fn () => $service->create($this->owner, $this->tenant->publicId, ['domain' => 'example.com', 'ses_connection_id' => $foreign->publicId]), 422, 'validation_failed');
        self::assertSame('/ses_connection_id', $refused->extra['errors'][0]['pointer']);
        self::assertSame('not_found', $refused->extra['errors'][0]['code']);

        $this->services->sesConnectionService()->delete($this->owner, $this->tenant->publicId, $connection->publicId);
        $this->assertRefused(fn () => $service->create($this->owner, $this->tenant->publicId, ['domain' => 'example.com', 'ses_connection_id' => $connection->publicId]), 409, 'parent_deleted');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM sending_domains'));
    }

    public function testOneLiveDomainPerTenantAndNameButAnotherTenantMayHaveIt(): void
    {
        $connection = $this->connection();
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->create($connection);
        $refused = $this->assertRefused(fn () => $this->create($connection, 'Example.com'), 422, 'validation_failed');
        self::assertSame(['/domain', 'taken'], [$refused->extra['errors'][0]['pointer'], $refused->extra['errors'][0]['code']]);

        $this->services->domainService()->delete($this->owner, $this->tenant->publicId, $domain->publicId);
        $this->aws->expectNewIdentity('example.com');
        $again = $this->create($connection);
        $this->assertRefused(fn () => $this->services->domainService()->restore($this->owner, $this->tenant->publicId, $domain->publicId), 409, 'restore_conflict');
        self::assertNotSame($domain->publicId, $again->publicId);
    }

    public function testRolesMembersAndViewersReadOwnersWrite(): void
    {
        $connection = $this->connection();
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->create($connection);
        $service = $this->services->domainService();
        foreach (['member', 'viewer'] as $role) {
            $person = $this->actorFor($this->member($this->tenant, $role));
            self::assertSame($domain->publicId, $service->get($person, $this->tenant->publicId, $domain->publicId)->publicId);
            self::assertCount(1, $service->list($person, $this->tenant->publicId, new \Mailkern\Db\ListQuery('active', 25, null, ''))->items);
            $this->assertRefused(fn () => $service->check($person, $this->tenant->publicId, $domain->publicId), 403, 'missing_scope');
            $this->assertRefused(fn () => $service->delete($person, $this->tenant->publicId, $domain->publicId), 403, 'missing_scope');
        }
        $stranger = $this->actorFor($this->member($this->tenant('Elsewhere'), 'owner'));
        $this->assertRefused(fn () => $service->get($stranger, $this->tenant->publicId, $domain->publicId), 404, 'not_found');
    }

    public function testUpdateSetsTheNewMailFromInSesAtOnce(): void
    {
        $connection = $this->connection();
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->create($connection);
        $this->assertRefused(fn () => $this->services->domainService()->update($this->owner, $this->tenant->publicId, $domain->publicId, null, ['mail_from_domain' => 'bounce.example.com']), 428, 'version_required');

        $this->aws->calls = [];
        $this->aws->expect(SesApi::SES, 'GetEmailIdentity', RecordingSesClient::identity('example.com', 'PENDING', null, 'mail.example.com'));
        $this->aws->expect(SesApi::SES, 'PutEmailIdentityMailFromAttributes', []);
        $updated = $this->services->domainService()->update($this->owner, $this->tenant->publicId, $domain->publicId, $domain->version, ['mail_from_domain' => 'bounce.example.com']);
        self::assertSame('bounce.example.com', $this->aws->calls[1]['args']['MailFromDomain']);
        self::assertSame(['bounce.example.com', $domain->version + 1], [$updated->mailFromDomain, $updated->version]);
        self::assertArrayHasKey('mail_from_mx bounce.example.com', $this->records($updated));
        self::assertArrayNotHasKey('mail_from_mx mail.example.com', $this->records($updated), 'The old MAIL FROM records are gone.');
        $this->assertRefused(fn () => $this->services->domainService()->update($this->owner, $this->tenant->publicId, $domain->publicId, $domain->version, ['mail_from_domain' => null]), 412, 'version_mismatch');

        $this->aws->expect(SesApi::SES, 'GetEmailIdentity', RecordingSesClient::identity('example.com', 'PENDING', null, 'bounce.example.com'));
        $this->aws->expect(SesApi::SES, 'PutEmailIdentityMailFromAttributes', []);
        $cleared = $this->services->domainService()->update($this->owner, $this->tenant->publicId, $domain->publicId, $updated->version, ['mail_from_domain' => null]);
        self::assertArrayNotHasKey('MailFromDomain', $this->aws->calls[3]['args'], "null: back to SES's own MAIL FROM.");
        self::assertSame(['dkim', 'dmarc'], array_values(array_unique(array_map(static fn (DnsRecord $r): string => $r->purpose, $this->services->domainService()->records($cleared)))));
    }

    public function testMovingToAnotherConnectionCreatesTheIdentityThere(): void
    {
        $ireland = $this->connection('Ireland', 'eu-west-1');
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->create($ireland);
        $virginia = $this->connection('Virginia', 'us-east-1');
        $this->aws->calls = [];
        $this->aws->expectNewIdentity('example.com');
        $moved = $this->services->domainService()->update($this->owner, $this->tenant->publicId, $domain->publicId, $domain->version, ['ses_connection_id' => $virginia->publicId]);
        self::assertSame(['Virginia', 'us-east-1', 'us-east-1'], [$moved->connectionName, $moved->identityRegion, $this->aws->calls[0]['region']]);
        self::assertSame('10 feedback-smtp.us-east-1.amazonses.com', $this->records($moved)['mail_from_mx mail.example.com']->expectedValue);
    }

    public function testANewKeyOrRegionOnTheConnectionStartsItsDomainsAgain(): void
    {
        $connection = $this->connection();
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->create($connection);
        $this->aws->expectWorkingKey('444455556666');
        $this->services->sesConnectionService()->update($this->owner, $this->tenant->publicId, $connection->publicId, $connection->version, ['region' => 'eu-central-1']);
        $reset = $this->services->domainService()->get($this->owner, $this->tenant->publicId, $domain->publicId);
        self::assertSame(['pending', null, []], [$reset->state, $reset->identityCreatedAt, $reset->dkimTokens]);
        self::assertStringContainsString('another key or region', $reset->stateReason);
        $detail = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'ses_connection.updated'"), true);
        self::assertSame(1, $detail['domains_reset'] ?? null, 'The audit trail says how many domains start again.');
    }

    public function testSoftDeleteKeepsEverythingAndRestoreFollowsItsParents(): void
    {
        $connection = $this->connection();
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->create($connection);
        $service = $this->services->domainService();
        $deleted = $service->delete($this->owner, $this->tenant->publicId, $domain->publicId);
        self::assertNotNull($deleted->deletedAt);
        self::assertSame($deleted->deletedAt, $service->delete($this->owner, $this->tenant->publicId, $domain->publicId)->deletedAt, 'Deleting again changes nothing.');
        self::assertCount(6, $this->records($deleted));
        $this->assertRefused(fn () => $service->check($this->owner, $this->tenant->publicId, $domain->publicId), 409, 'deleted');
        $this->assertRefused(fn () => $service->update($this->owner, $this->tenant->publicId, $domain->publicId, $deleted->version, ['mail_from_domain' => null]), 409, 'deleted');

        $this->services->sesConnectionService()->delete($this->owner, $this->tenant->publicId, $connection->publicId);
        $this->assertRefused(fn () => $service->restore($this->owner, $this->tenant->publicId, $domain->publicId), 409, 'parent_deleted');
        $this->services->sesConnectionService()->restore($this->owner, $this->tenant->publicId, $connection->publicId);
        $restored = $service->restore($this->owner, $this->tenant->publicId, $domain->publicId);
        self::assertSame([null, 'verifying'], [$restored->deletedAt, $restored->state]);
        $this->assertRefused(fn () => $service->restore($this->owner, $this->tenant->publicId, $domain->publicId), 409, 'not_deleted');
        self::assertSame(['domain.created', 'domain.checked', 'domain.deleted', 'domain.restored'], $this->db->column("SELECT action FROM audit_events WHERE target_type = 'domain' ORDER BY id"));
    }

    public function testCheckIsRefusedWhileTheConnectionIsDeleted(): void
    {
        $connection = $this->connection();
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->create($connection);
        $this->services->sesConnectionService()->delete($this->owner, $this->tenant->publicId, $connection->publicId);
        $this->assertRefused(fn () => $this->check($domain), 409, 'parent_deleted');
        self::assertNull($this->services->domainService()->refresh($domain->id), 'Nor is it checked on schedule.');
    }

    public function testHardDeleteCascadesItsDnsRecords(): void
    {
        $connection = $this->connection();
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->create($connection);
        $service = $this->services->domainService();
        $this->assertRefused(fn () => $service->previewHardDelete($this->owner, $this->tenant->publicId, $domain->publicId), 409, 'not_deleted');
        $service->delete($this->owner, $this->tenant->publicId, $domain->publicId);
        $preview = $service->previewHardDelete($this->owner, $this->tenant->publicId, $domain->publicId);
        self::assertSame(['type' => 'domain', 'id' => $domain->publicId, 'name' => 'example.com'], $preview['resource']);
        self::assertSame([['dns_record', 6]], array_map(static fn (array $e): array => [$e['type'], $e['count']], $preview['will_delete']));
        self::assertStringContainsString('SES identity', $preview['will_delete'][0]['description']);
        self::assertSame([], $preview['blocked_by']);
        $this->assertRefused(fn () => $service->hardDelete($this->owner, $this->tenant->publicId, $domain->publicId, null), 428, 'confirmation_required');

        $service->hardDelete($this->owner, $this->tenant->publicId, $domain->publicId, $preview['confirm_token']);
        self::assertSame([0, 0], [(int) $this->db->value('SELECT COUNT(*) FROM sending_domains'), (int) $this->db->value('SELECT COUNT(*) FROM dns_records')]);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'domain.erased'"));
        self::assertSame(0, count($this->aws->pending()), 'Nothing is asked of AWS: the identity stays in the tenant\'s account.');
    }

    public function testHardDeleteDetachesTheDomainFromApiKeysAndNamesKeysLeftEmpty(): void
    {
        $connection = $this->connection();
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->create($connection);
        $this->aws->expectNewIdentity('example.org');
        $other = $this->create($connection, 'example.org');
        $keys = $this->services->apiKeyService();
        $only = $keys->create($this->owner, $this->tenant->publicId, ['name' => 'Only example.com', 'domains' => [$domain->publicId]])['key'];
        $both = $keys->create($this->owner, $this->tenant->publicId, ['name' => 'Both', 'domains' => [$domain->publicId, $other->publicId]])['key'];
        $free = $keys->create($this->owner, $this->tenant->publicId, ['name' => 'Every domain'])['key'];
        self::assertSame([[$domain->publicId], null], [$only->toApi('t')['domains'], $free->toApi('t')['domains']]);

        $service = $this->services->domainService();
        $service->delete($this->owner, $this->tenant->publicId, $domain->publicId);
        $preview = $service->previewHardDelete($this->owner, $this->tenant->publicId, $domain->publicId);
        self::assertSame('api_key_domain', $preview['will_detach'][0]['type']);
        self::assertSame(2, $preview['will_detach'][0]['count']);
        self::assertStringContainsString("Only example.com ({$only->publicId})", $preview['will_detach'][0]['description']);
        self::assertStringNotContainsString($both->publicId, $preview['will_detach'][0]['description'], 'A key that keeps another domain is not named.');

        $service->hardDelete($this->owner, $this->tenant->publicId, $domain->publicId, $preview['confirm_token']);
        $reload = fn (string $id): array => $keys->get($this->owner, $this->tenant->publicId, $id)->toApi('t');
        self::assertSame([], $reload($only->publicId)['domains'], 'Still restricted, now to no domain: it does not widen to every domain.');
        self::assertSame([$other->publicId], $reload($both->publicId)['domains']);
        self::assertNull($reload($free->publicId)['domains']);
    }

    public function testAKeyCanOnlyBeRestrictedToLiveDomainsOfItsTenant(): void
    {
        $connection = $this->connection();
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->create($connection);
        $keys = $this->services->apiKeyService();
        $refused = $this->assertRefused(fn () => $keys->create($this->owner, $this->tenant->publicId, ['name' => 'k', 'domains' => ['dom_01JEXAMP1E0000000000000000']]), 422, 'validation_failed');
        self::assertSame(['/domains/0', 'not_found'], [$refused->extra['errors'][0]['pointer'], $refused->extra['errors'][0]['code']]);
        $this->services->domainService()->delete($this->owner, $this->tenant->publicId, $domain->publicId);
        $refused = $this->assertRefused(fn () => $keys->create($this->owner, $this->tenant->publicId, ['name' => 'k', 'domains' => [$domain->publicId]]), 422, 'validation_failed');
        self::assertSame('deleted', $refused->extra['errors'][0]['code']);

        $key = $keys->create($this->owner, $this->tenant->publicId, ['name' => 'k'])['key'];
        $restricted = $keys->update($this->owner, $this->tenant->publicId, $key->publicId, $key->version, ['domains' => []]);
        self::assertSame([[], $key->version + 1], [$restricted->toApi('t')['domains'], $restricted->version]);
        self::assertNull($keys->update($this->owner, $this->tenant->publicId, $key->publicId, $restricted->version, ['domains' => null])->toApi('t')['domains']);
    }

    public function testErasingTheTenantErasesItsDomainsAndConnections(): void
    {
        $connection = $this->connection();
        $this->aws->expectNewIdentity('example.com');
        $this->create($connection);
        $operator = $this->operatorActor();
        $tenants = $this->services->tenantService();
        $tenants->delete($operator, $this->tenant->publicId);
        $preview = $tenants->previewHardDelete($operator, $this->tenant->publicId);
        $counts = array_column($preview['will_delete'], 'count', 'type');
        self::assertSame([1, 6, 1], [$counts['sending_domain'], $counts['dns_record'], $counts['ses_connection']]);
        $tenants->hardDelete($operator, $this->tenant->publicId, $preview['confirm_token']);
        self::assertSame([0, 0, 0], [(int) $this->db->value('SELECT COUNT(*) FROM sending_domains'), (int) $this->db->value('SELECT COUNT(*) FROM dns_records'), (int) $this->db->value('SELECT COUNT(*) FROM ses_connections')]);
    }

    public function testTheScheduledCheckTakesDueDomainsAndAuditsAStateChange(): void
    {
        $connection = $this->connection();
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->create($connection);
        $task = new DomainRefreshTask($this->services->domainRepository(), $this->services->domainService(), new Logger('error'));
        self::assertSame(600, $task->intervalSeconds());
        self::assertSame('checked 0 of 0', $task->run($this->clock->now()), 'Just checked: not due.');

        $this->clock->advance('PT10M');
        $this->dns->publishDomain('example.com');
        $this->aws->expect(SesApi::SES, 'GetEmailIdentity', RecordingSesClient::identity('example.com', 'SUCCESS', null, 'mail.example.com', 'SUCCESS'));
        self::assertSame('checked 1 of 1', $task->run($this->clock->now()), 'Verifying: due after 10 minutes.');
        $verified = $this->services->domainService()->get($this->owner, $this->tenant->publicId, $domain->publicId);
        self::assertSame('verified', $verified->state);
        $detail = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'domain.state_changed'"), true);
        self::assertSame(['verifying', 'verified'], [$detail['from'], $detail['to']]);
        self::assertSame('system', $this->db->value("SELECT actor_type FROM audit_events WHERE action = 'domain.state_changed'"));

        $this->clock->advance('PT30M');
        self::assertSame('checked 0 of 0', $task->run($this->clock->now()), 'Verified: due after an hour, not 30 minutes.');
        $this->clock->advance('PT30M');
        $this->aws->expect(SesApi::SES, 'GetEmailIdentity', RecordingSesClient::identity('example.com', 'SUCCESS', null, 'mail.example.com', 'SUCCESS'));
        self::assertSame('checked 1 of 1', $task->run($this->clock->now()));
    }
}
