<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Delivery\Providers\ErrorCategory;
use Mailkern\Delivery\Providers\ProviderException;
use Mailkern\Delivery\Providers\Ses\NoLiveCallsSesApiFactory;
use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Jobs\Tasks\ConnectionRefreshTask;
use Mailkern\Kernel\Config;
use Mailkern\Kernel\Logger;
use Mailkern\Kernel\Services;
use Mailkern\SesConnections\SesConnection;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;

/**
 * SES connections through their service, against the real database and a recorded AWS: the check and the
 * state machine, the stored key, roles and scopes, soft delete and restore, hard delete and the tenant's
 * cascade, and the scheduled check.
 */
final class SesConnectionServiceTest extends AppTestCase
{
    private const string KEY = 'AKIAIOSFODNN7EXAMPLE';
    private const string SECRET = 'a-secret-access-key-value-0001';

    private RecordingSesClient $aws;
    private Tenant $tenant;
    private Actor $owner;

    protected function setUp(): void
    {
        parent::setUp();
        $this->aws = new RecordingSesClient();
        $this->services->useSesApis($this->aws);
        $this->tenant = $this->tenant();
        $this->owner = $this->actorFor($this->member($this->tenant, 'owner', 'owner@example.com'));
    }

    protected function tearDown(): void
    {
        self::assertSame([], $this->aws->pending(), 'Every expected AWS call was made.');
        parent::tearDown();
    }

    /** @param array<string, mixed> $input */
    private function create(array $input = []): SesConnection
    {
        return $this->services->sesConnectionService()->create($this->owner, $this->tenant->publicId, $input + ['region' => 'eu-west-1']);
    }

    private function reload(SesConnection $c): SesConnection
    {
        return $this->services->sesConnectionService()->get($this->owner, $this->tenant->publicId, $c->publicId);
    }

    public function testCreateWithAKeyChecksItAtOnceAndSetsUpFeedback(): void
    {
        $this->aws->expectWorkingKey('444455556666', sandbox: true);
        $c = $this->create(['name' => 'Production', 'access_key_id' => self::KEY, 'secret_access_key' => self::SECRET]);

        self::assertSame(['sandbox', '444455556666'], [$c->state, $c->awsAccountId]);
        self::assertStringContainsString('sandbox in eu-west-1', $c->stateReason);
        self::assertSame([true, true, 200, 1.0, 3], [$c->sandbox, $c->sendingEnabled, $c->max24hSend, $c->maxSendRate, $c->sentLast24h]);
        self::assertSame('arn:aws:sns:eu-west-1:444455556666:mailkern-feedback-test', $c->snsTopicArn);
        self::assertNotNull($c->feedbackConfiguredAt);
        self::assertNotNull($c->keyVerifiedAt);
        self::assertNull($c->lastError);
        self::assertStringStartsWith('mailkern-', $c->configurationSet);
        self::assertSame(['sts:GetCallerIdentity', 'sesv2:GetAccount', 'sesv2:CreateConfigurationSet', 'sns:CreateTopic', 'sesv2:CreateConfigurationSetEventDestination'], $this->aws->operations());
        self::assertSame([self::KEY, self::SECRET, 'eu-west-1'], [$this->aws->calls[0]['key'], $this->aws->calls[0]['secret'], $this->aws->calls[0]['region']], 'AWS gets the decrypted key, in the region.');

        $stored = (string) $this->db->value('SELECT secret_access_key_encrypted FROM ses_connections WHERE id = ?', [$c->id]);
        self::assertStringStartsWith('v1.', $stored);
        self::assertStringNotContainsString(self::SECRET, $stored);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM ses_quota_samples WHERE ses_connection_id = ?', [$c->id]));
        self::assertSame(['ses_connection.created', 'ses_connection.checked'], $this->db->column("SELECT action FROM audit_events WHERE target_public_id = ? ORDER BY id", [$c->publicId]));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM audit_events WHERE detail LIKE ?', ['%' . self::SECRET . '%']));
    }

    public function testConnectionStateMachineFromPendingCredentialsToReady(): void
    {
        $service = $this->services->sesConnectionService();
        $c = $this->create();
        self::assertSame(['pending_credentials', null, false], [$c->state, $c->accessKeyId, $c->hasKey()]);
        self::assertSame([], $this->aws->calls, 'Without a key there is nothing to ask AWS.');

        // AWS refuses the key: the connection says why and keeps the pair so it can be corrected.
        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::error('InvalidClientTokenId', 403, 'The security token included in the request is invalid'));
        $c = $service->update($this->owner, $this->tenant->publicId, $c->publicId, $c->version, ['access_key_id' => self::KEY, 'secret_access_key' => self::SECRET]);
        self::assertSame('credentials_invalid', $c->state);
        self::assertStringContainsString('does not recognise that access key ID', $c->stateReason);
        self::assertSame(self::KEY, $c->accessKeyId);
        self::assertNotNull($c->lastCheckedAt);

        // A key that works, on an account in the sandbox: feedback is set up on the way.
        $this->aws->expectWorkingKey(sandbox: true);
        $c = $service->update($this->owner, $this->tenant->publicId, $c->publicId, $c->version, ['access_key_id' => 'AKIAWORKINGKEY000001', 'secret_access_key' => self::SECRET]);
        self::assertSame('sandbox', $c->state);

        // AWS grants production access: the next check reads it. Feedback is not set up twice.
        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::callerIdentity());
        $this->aws->expect(SesApi::SES, 'GetAccount', RecordingSesClient::account(false, true, 50000, 14.0, 10));
        $c = $service->check($this->owner, $this->tenant->publicId, $c->publicId);
        self::assertSame(['ready', 'Ready to send.', 50000], [$c->state, $c->stateReason, $c->max24hSend]);

        // AWS switches sending off for the account.
        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::callerIdentity());
        $this->aws->expect(SesApi::SES, 'GetAccount', RecordingSesClient::account(false, false));
        $c = $service->check($this->owner, $this->tenant->publicId, $c->publicId);
        self::assertSame('degraded', $c->state);

        // A person pauses it; checks go on, the state stays paused until it is resumed.
        $c = $service->update($this->owner, $this->tenant->publicId, $c->publicId, $c->version, ['paused' => true]);
        self::assertSame(['paused', true], [$c->state, $c->paused]);
        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::callerIdentity());
        $this->aws->expect(SesApi::SES, 'GetAccount', RecordingSesClient::account(false, true));
        self::assertSame('paused', $service->check($this->owner, $this->tenant->publicId, $c->publicId)->state);
        $c = $service->update($this->owner, $this->tenant->publicId, $c->publicId, $this->reload($c)->version, ['paused' => false]);
        self::assertSame('ready', $c->state, 'Resumed: the state comes from what the last check found.');

        // The tenant deletes the key in AWS: the next check marks the connection as refused.
        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::error('InvalidClientTokenId', 403, 'invalid'));
        self::assertSame('credentials_invalid', $service->check($this->owner, $this->tenant->publicId, $c->publicId)->state);
    }

    public function testWhenAwsCannotBeReachedTheStateStaysAndTheErrorIsShown(): void
    {
        $this->aws->expectWorkingKey(sandbox: false);
        $c = $this->create(['access_key_id' => self::KEY, 'secret_access_key' => self::SECRET]);
        self::assertSame('ready', $c->state);

        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::error('', 0, 'cURL error 6: Could not resolve host', true));
        $c = $this->services->sesConnectionService()->check($this->owner, $this->tenant->publicId, $c->publicId);
        self::assertSame('ready', $c->state);
        self::assertSame('AWS could not be reached. Try again in a minute.', $c->lastError);
        self::assertNotNull($c->keyVerifiedAt, 'An unreachable AWS proves nothing against the key.');

        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::callerIdentity());
        $this->aws->expect(SesApi::SES, 'GetAccount', RecordingSesClient::account(false));
        self::assertNull($this->services->sesConnectionService()->check($this->owner, $this->tenant->publicId, $c->publicId)->lastError, 'The next good check clears the error.');
    }

    public function testAFeedbackSetUpAwsRefusesLeavesFeedbackPendingAndTheNextCheckTriesAgain(): void
    {
        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::callerIdentity());
        $this->aws->expect(SesApi::SES, 'GetAccount', RecordingSesClient::account(false));
        $this->aws->expect(SesApi::SES, 'CreateConfigurationSet', []);
        $this->aws->expect(SesApi::SNS, 'CreateTopic', RecordingSesClient::error('AuthorizationError', 403, 'not authorized'));
        $c = $this->create(['access_key_id' => self::KEY, 'secret_access_key' => self::SECRET]);
        self::assertSame('feedback_pending', $c->state);
        self::assertStringContainsString('SNS could not create the feedback topic: AuthorizationError', $c->stateReason);
        self::assertNull($c->feedbackConfiguredAt);

        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::callerIdentity());
        $this->aws->expect(SesApi::SES, 'GetAccount', RecordingSesClient::account(false));
        $this->aws->expectFeedbackSetUp();
        self::assertSame('ready', $this->services->sesConnectionService()->check($this->owner, $this->tenant->publicId, $c->publicId)->state);
    }

    public function testTheTestEnvironmentNeverCallsAwsWithoutAFake(): void
    {
        // Services as a test gets them before it puts a fake in place: no call can leave the process.
        $plain = new Services(Config::fromEnvironment(), $this->clock);
        self::assertInstanceOf(NoLiveCallsSesApiFactory::class, $plain->sesApis());
        $c = $plain->sesConnectionService()->create($this->owner, $this->tenant->publicId, ['region' => 'eu-west-1', 'access_key_id' => self::KEY, 'secret_access_key' => self::SECRET]);
        self::assertSame(['pending_credentials', 'AWS could not be reached. Try again in a minute.'], [$c->state, $c->lastError]);
        self::assertSame([], $this->aws->calls);
    }

    public function testTheStoredSecretIsBoundToItsOwnConnection(): void
    {
        // The encryption context is the connection's public id, so a secret column copied onto another
        // connection decrypts to nothing instead of acting in someone else's AWS account.
        $this->aws->expectWorkingKey();
        $a = $this->create(['name' => 'A', 'access_key_id' => self::KEY, 'secret_access_key' => self::SECRET]);
        $b = $this->create(['name' => 'B']);
        $stolen = (string) $this->db->value('SELECT secret_access_key_encrypted FROM ses_connections WHERE id = ?', [$a->id]);
        $this->db->update('ses_connections', ['access_key_id' => self::KEY, 'secret_access_key_encrypted' => $stolen], ['id' => $b->id]);
        $calls = count($this->aws->calls);

        $b = $this->services->sesConnectionService()->check($this->owner, $this->tenant->publicId, $b->publicId);
        self::assertSame('credentials_invalid', $b->state);
        self::assertStringContainsString('could not be read', $b->stateReason);
        self::assertCount($calls, $this->aws->calls, 'Nothing was sent to AWS with a secret that is not this connection\'s.');
    }

    public function testAConnectionWithNoKeyOrAnUnreadableSecretIsReportedNotThrown(): void
    {
        $c = $this->create();
        try {
            $this->services->sesClientFactory()->credentials($c);
            self::fail('A connection without a key must be reported.');
        } catch (ProviderException $e) {
            self::assertSame(ErrorCategory::Config, $e->category);
            self::assertStringContainsString('no AWS access key', $e->getMessage());
        }
        $checked = $this->services->sesConnectionService()->check($this->owner, $this->tenant->publicId, $c->publicId);
        self::assertSame(['pending_credentials', null], [$checked->state, $checked->lastError]);
        self::assertNotNull($checked->lastCheckedAt);

        $this->db->update('ses_connections', ['access_key_id' => self::KEY, 'secret_access_key_encrypted' => 'not-a-ciphertext'], ['id' => $c->id]);
        $checked = $this->services->sesConnectionService()->check($this->owner, $this->tenant->publicId, $c->publicId);
        self::assertSame('credentials_invalid', $checked->state);
        self::assertSame('The stored AWS secret key could not be read. Enter the key pair again.', $checked->stateReason);
        self::assertSame([], $this->aws->calls);
    }

    public function testAChangeMadeWhileAwsAnswersWinsOverTheCheck(): void
    {
        $service = $this->services->sesConnectionService();
        $this->aws->expectWorkingKey();
        $c = $this->create(['access_key_id' => self::KEY, 'secret_access_key' => self::SECRET]);
        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::callerIdentity());
        $this->aws->expect(SesApi::SES, 'GetAccount', function () use ($service, $c): array {
            // Someone renames the connection while AWS is still answering the check.
            $service->update($this->owner, $this->tenant->publicId, $c->publicId, $this->reload($c)->version, ['name' => 'Renamed meanwhile']);
            return RecordingSesClient::account(false, true, 99999);
        });
        $after = $service->check($this->owner, $this->tenant->publicId, $c->publicId);
        self::assertSame('Renamed meanwhile', $after->name);
        self::assertSame(200, $after->max24hSend, 'The check\'s results were dropped.');
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM ses_quota_samples WHERE ses_connection_id = ?', [$c->id]));
    }

    public function testANewRegionOrKeyForgetsWhatTheOldOneProved(): void
    {
        $service = $this->services->sesConnectionService();
        $this->aws->expectWorkingKey(sandbox: false);
        $c = $this->create(['access_key_id' => self::KEY, 'secret_access_key' => self::SECRET]);
        self::assertSame('ready', $c->state);

        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::error('', 0, 'cURL error 28: timed out', true));
        $c = $service->update($this->owner, $this->tenant->publicId, $c->publicId, $c->version, ['region' => 'us-east-1']);
        self::assertSame(['us-east-1', 'pending_credentials', null, null, null], [$c->region, $c->state, $c->snsTopicArn, $c->sandbox, $c->max24hSend]);
        self::assertSame('us-east-1', end($this->aws->calls)['region']);
    }

    public function testRenamingNeedsAFreeNameAndAStaleVersionIsRefused(): void
    {
        $service = $this->services->sesConnectionService();
        $a = $this->create(['name' => 'A']);
        $this->tick();
        $b = $this->create(['name' => 'B']);
        $this->assertRefused(fn () => $this->create(['name' => 'A']), 422, 'validation_failed');
        $this->assertRefused(fn () => $service->update($this->owner, $this->tenant->publicId, $b->publicId, $b->version, ['name' => 'A']), 422, 'validation_failed');
        $this->assertRefused(fn () => $service->update($this->owner, $this->tenant->publicId, $b->publicId, $b->version + 1, ['name' => 'C']), 412, 'version_mismatch');
        $this->assertRefused(fn () => $service->update($this->owner, $this->tenant->publicId, $b->publicId, null, ['name' => 'C']), 428, 'version_required');
        self::assertSame('C', $service->update($this->owner, $this->tenant->publicId, $b->publicId, $b->version, ['name' => 'C'])->name);
        self::assertSame(2, (int) $this->db->value('SELECT COUNT(*) FROM ses_connections WHERE tenant_id = ?', [$this->tenant->id]));
        self::assertSame('A', $a->name);
    }

    public function testSoftDeleteKeepsTheKeyAndRestoreBringsTheConnectionBackAsItWas(): void
    {
        $service = $this->services->sesConnectionService();
        $this->aws->expectWorkingKey(sandbox: false);
        $c = $this->create(['name' => 'Production', 'access_key_id' => self::KEY, 'secret_access_key' => self::SECRET]);
        $secret = (string) $this->db->value('SELECT secret_access_key_encrypted FROM ses_connections WHERE id = ?', [$c->id]);

        $deleted = $service->delete($this->owner, $this->tenant->publicId, $c->publicId);
        self::assertNotNull($deleted->deletedAt);
        self::assertSame($deleted->deletedAt, $service->delete($this->owner, $this->tenant->publicId, $c->publicId)->deletedAt, 'Deleting again is harmless.');
        $this->assertRefused(fn () => $service->update($this->owner, $this->tenant->publicId, $c->publicId, $deleted->version, ['name' => 'X']), 409, 'deleted');
        $this->assertRefused(fn () => $service->check($this->owner, $this->tenant->publicId, $c->publicId), 409, 'deleted');

        // The name is free while it is deleted; restoring it then is refused until the other one is renamed.
        $other = $this->create(['name' => 'Production']);
        $this->assertRefused(fn () => $service->restore($this->owner, $this->tenant->publicId, $c->publicId), 409, 'restore_conflict');
        $service->update($this->owner, $this->tenant->publicId, $other->publicId, $other->version, ['name' => 'Staging']);
        $restored = $service->restore($this->owner, $this->tenant->publicId, $c->publicId);
        self::assertSame([null, 'ready', self::KEY], [$restored->deletedAt, $restored->state, $restored->accessKeyId]);
        self::assertSame($secret, (string) $this->db->value('SELECT secret_access_key_encrypted FROM ses_connections WHERE id = ?', [$c->id]));
        $this->assertRefused(fn () => $service->restore($this->owner, $this->tenant->publicId, $c->publicId), 409, 'not_deleted');
        self::assertSame(['ses_connection.created', 'ses_connection.checked', 'ses_connection.deleted', 'ses_connection.restored'], $this->db->column('SELECT action FROM audit_events WHERE target_public_id = ? ORDER BY id', [$c->publicId]));
    }

    public function testAConnectionOfADeletedTenantCannotBeAddedCheckedOrRestored(): void
    {
        $service = $this->services->sesConnectionService();
        $c = $this->create();
        $service->delete($this->owner, $this->tenant->publicId, $c->publicId);
        $op = $this->operatorActor();
        $this->services->tenantService()->delete($op, $this->tenant->publicId);
        $this->assertRefused(fn () => $service->create($op, $this->tenant->publicId, ['region' => 'eu-west-1']), 409, 'parent_deleted');
        $this->assertRefused(fn () => $service->restore($op, $this->tenant->publicId, $c->publicId), 409, 'parent_deleted');
        $live = (int) $this->db->value('SELECT COUNT(*) FROM ses_connections WHERE deleted_at IS NULL');
        self::assertSame(0, $live);
    }

    public function testHardDeleteCascadesItsQuotaSamplesAndItsStoredKey(): void
    {
        $service = $this->services->sesConnectionService();
        $this->aws->expectWorkingKey();
        $c = $this->create(['access_key_id' => self::KEY, 'secret_access_key' => self::SECRET]);
        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::callerIdentity());
        $this->aws->expect(SesApi::SES, 'GetAccount', RecordingSesClient::account());
        $service->check($this->owner, $this->tenant->publicId, $c->publicId);
        $this->assertRefused(fn () => $service->previewHardDelete($this->owner, $this->tenant->publicId, $c->publicId), 409, 'not_deleted');

        $service->delete($this->owner, $this->tenant->publicId, $c->publicId);
        $preview = $service->previewHardDelete($this->owner, $this->tenant->publicId, $c->publicId);
        self::assertSame([['ses_quota_sample', 2], ['aws_access_key', 1]], array_map(static fn (array $e): array => [$e['type'], $e['count']], $preview['will_delete']));
        self::assertSame([], $preview['blocked_by']);
        $this->assertRefused(fn () => $service->hardDelete($this->owner, $this->tenant->publicId, $c->publicId, null), 428, 'confirmation_required');
        $service->hardDelete($this->owner, $this->tenant->publicId, $c->publicId, $preview['confirm_token']);

        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM ses_connections WHERE id = ?', [$c->id]));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM ses_quota_samples WHERE ses_connection_id = ?', [$c->id]));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'ses_connection.erased' AND target_public_id = ?", [$c->publicId]));
        $this->assertRefused(fn () => $service->get($this->owner, $this->tenant->publicId, $c->publicId), 404, 'not_found');
    }

    public function testHardDeleteIsBlockedByItsDomains(): void
    {
        $this->services->useDnsResolver(new FakeDnsResolver());
        $service = $this->services->sesConnectionService();
        $c = $this->create(['name' => 'Keyless']);
        $domains = $this->services->domainService();
        $live = $domains->create($this->owner, $this->tenant->publicId, ['domain' => 'example.com', 'ses_connection_id' => $c->publicId]);
        $gone = $domains->create($this->owner, $this->tenant->publicId, ['domain' => 'example.org', 'ses_connection_id' => $c->publicId]);
        $domains->delete($this->owner, $this->tenant->publicId, $gone->publicId);

        $service->delete($this->owner, $this->tenant->publicId, $c->publicId);
        $preview = $service->previewHardDelete($this->owner, $this->tenant->publicId, $c->publicId);
        self::assertSame([['domain', 2]], array_map(static fn (array $e): array => [$e['type'], $e['count']], $preview['blocked_by']), 'A soft-deleted domain blocks too: it may be restored.');
        self::assertStringContainsString('example.com, example.org (deleted)', $preview['blocked_by'][0]['description']);
        self::assertNull($preview['confirm_token']);
        $this->assertRefused(fn () => $service->hardDelete($this->owner, $this->tenant->publicId, $c->publicId, 'anything'), 409, 'blocked');

        foreach ([$live, $gone] as $domain) {
            if ($domain === $live) {
                $domains->delete($this->owner, $this->tenant->publicId, $domain->publicId);
            }
            $domainPreview = $domains->previewHardDelete($this->owner, $this->tenant->publicId, $domain->publicId);
            $domains->hardDelete($this->owner, $this->tenant->publicId, $domain->publicId, $domainPreview['confirm_token']);
        }
        $preview = $service->previewHardDelete($this->owner, $this->tenant->publicId, $c->publicId);
        self::assertSame([], $preview['blocked_by']);
        $service->hardDelete($this->owner, $this->tenant->publicId, $c->publicId, $preview['confirm_token']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM ses_connections WHERE id = ?', [$c->id]));
    }

    public function testTenantHardDeleteCascadesItsConnectionsAndTheirQuotaSamples(): void
    {
        $this->aws->expectWorkingKey();
        $this->create(['name' => 'Live', 'access_key_id' => self::KEY, 'secret_access_key' => self::SECRET]);
        $deleted = $this->create(['name' => 'Deleted']);
        $this->services->sesConnectionService()->delete($this->owner, $this->tenant->publicId, $deleted->publicId);
        $other = $this->tenant('Other');
        $this->services->sesConnectionService()->create($this->operatorActor(), $other->publicId, ['region' => 'eu-west-1']);

        $op = $this->operatorActor();
        $tenants = $this->services->tenantService();
        $tenants->delete($op, $this->tenant->publicId);
        $preview = $tenants->previewHardDelete($op, $this->tenant->publicId);
        $deletes = array_column($preview['will_delete'], 'count', 'type');
        self::assertSame([2, 1], [$deletes['ses_connection'], $deletes['ses_quota_sample']]);
        $tenants->hardDelete($op, $this->tenant->publicId, $preview['confirm_token']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM ses_connections WHERE tenant_id = ?', [$this->tenant->id]));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM ses_quota_samples WHERE tenant_id = ?', [$this->tenant->id]));
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM ses_connections WHERE tenant_id = ?', [$other->id]), 'Another tenant\'s connection stays.');
    }

    public function testRolesAndScopesDecideWhoMayReadChangeCheckAndDelete(): void
    {
        $service = $this->services->sesConnectionService();
        $c = $this->create();
        $member = $this->actorFor($this->member($this->tenant, 'member'));
        $viewer = $this->actorFor($this->member($this->tenant, 'viewer'));
        foreach ([$member, $viewer] as $reader) {
            self::assertSame($c->publicId, $service->get($reader, $this->tenant->publicId, $c->publicId)->publicId);
            self::assertCount(1, $service->list($reader, $this->tenant->publicId, new \Mailkern\Db\ListQuery())->items);
            $this->assertRefused(fn () => $service->create($reader, $this->tenant->publicId, ['region' => 'eu-west-1']), 403, 'missing_scope');
            $this->assertRefused(fn () => $service->check($reader, $this->tenant->publicId, $c->publicId), 403, 'missing_scope');
            $this->assertRefused(fn () => $service->update($reader, $this->tenant->publicId, $c->publicId, $c->version, ['paused' => true]), 403, 'missing_scope');
            $this->assertRefused(fn () => $service->delete($reader, $this->tenant->publicId, $c->publicId), 403, 'missing_scope');
        }
        $writer = $this->key($this->tenant, [Scope::SES_CONNECTIONS_READ, Scope::SES_CONNECTIONS_WRITE])['actor'];
        self::assertSame('By a key', $service->update($writer, $this->tenant->publicId, $c->publicId, $c->version, ['name' => 'By a key'])->name);
        $this->assertRefused(fn () => $service->delete($writer, $this->tenant->publicId, $c->publicId), 403, 'missing_scope');
        $outsider = $this->actorFor($this->plainUser('outsider@example.com'));
        $this->assertRefused(fn () => $service->get($outsider, $this->tenant->publicId, $c->publicId), 404, 'not_found');
    }

    public function testRefreshTaskChecksDueSesConnectionsAndSurvivesFailures(): void
    {
        $service = $this->services->sesConnectionService();
        $this->aws->expectWorkingKey(sandbox: true);
        $due = $this->create(['name' => 'Due', 'access_key_id' => self::KEY, 'secret_access_key' => self::SECRET]);
        $this->aws->expectWorkingKey(sandbox: true);
        $broken = $this->create(['name' => 'Broken', 'access_key_id' => 'AKIABROKENBROKEN01', 'secret_access_key' => self::SECRET]);
        $this->aws->expectWorkingKey(sandbox: true);
        $gone = $this->create(['name' => 'Gone', 'access_key_id' => 'AKIAGONEGONEGONE01', 'secret_access_key' => self::SECRET]);
        $service->delete($this->owner, $this->tenant->publicId, $gone->publicId);
        $this->create(['name' => 'Keyless']);

        // Two hours on: the due ones are checked, oldest first; one blows up in the middle.
        $this->clock->advance('PT2H');
        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::callerIdentity());
        $this->aws->expect(SesApi::SES, 'GetAccount', RecordingSesClient::account(false));
        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', static fn (): array => throw new \RuntimeException('a bug in one check'));
        $logged = fopen('php://memory', 'w+b');
        $task = new ConnectionRefreshTask($this->services->sesConnectionRepository(), $service, new Logger('info', $logged));
        $summary = $task->run($this->clock->now());

        self::assertSame('checked 1 of 2, 1 failed', $summary);
        self::assertSame('ready', $this->reload($due)->state);
        self::assertSame('sandbox', $this->reload($broken)->state);
        rewind($logged);
        self::assertStringContainsString('SES connection check failed', (string) stream_get_contents($logged));
        $change = $this->db->row("SELECT actor_type, detail FROM audit_events WHERE action = 'ses_connection.state_changed' AND target_public_id = ?", [$due->publicId]);
        self::assertSame('system', $change['actor_type'] ?? null);
        self::assertSame(['from' => 'sandbox', 'to' => 'ready'], array_intersect_key(json_decode((string) $change['detail'], true), ['from' => 1, 'to' => 1]));

        // The one checked just now is not due again for an hour; the one that failed is, at the next run.
        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::callerIdentity());
        $this->aws->expect(SesApi::SES, 'GetAccount', RecordingSesClient::account(true));
        self::assertSame('checked 1 of 1', $task->run($this->clock->now()));
        self::assertSame('AKIABROKENBROKEN01', $this->aws->calls[array_key_last($this->aws->calls)]['key']);
        self::assertSame('checked 0 of 0', $task->run($this->clock->now()));
    }
}
