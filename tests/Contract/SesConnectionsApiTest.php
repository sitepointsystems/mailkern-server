<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Kernel\Logger;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;

/** /v1/tenants/{tenant}/ses-connections over HTTP, driven by a tenant's own API key, against a recorded AWS. */
final class SesConnectionsApiTest extends AppTestCase
{
    private const string KEY = 'AKIAIOSFODNN7EXAMPLE';
    private const string SECRET = 'Contract+Test/Secret+Access+Key+0042';

    private RecordingSesClient $aws;

    protected function setUp(): void
    {
        parent::setUp();
        $this->aws = new RecordingSesClient();
        $this->services->useSesApis($this->aws);
    }

    protected function tearDown(): void
    {
        self::assertSame([], $this->aws->pending(), 'Every expected AWS call was made.');
        parent::tearDown();
    }

    public function testAKeyManagesTheConnectionsOfItsTenantThroughTheWholeLifecycle(): void
    {
        $tenant = $this->tenant();
        $admin = $this->key($tenant, Scope::ALL, 'Admin key');
        $base = "/v1/tenants/{$tenant->publicId}/ses-connections";

        $this->aws->expectWorkingKey(sandbox: true);
        $created = $this->http('POST', $base, $admin['secret'], ['name' => 'Production', 'region' => 'eu-west-1', 'access_key_id' => self::KEY, 'secret_access_key' => self::SECRET]);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('ses_connections.create', 201, $created->data());
        $id = $created->data()['id'];
        self::assertStringStartsWith('conn_', $id);
        self::assertSame(['sandbox', true, self::KEY, '444455556666'], [$created->data()['state'], $created->data()['has_secret'], $created->data()['access_key_id'], $created->data()['aws_account_id']]);
        self::assertSame(['max_24h_send' => 200, 'max_send_rate' => 1.0, 'sent_last_24h' => 3], $created->data()['quota']);

        $got = $this->http('GET', "$base/$id", $admin['secret']);
        self::assertSame(200, $got->status);
        $this->assertMatchesResponseSchema('ses_connections.get', 200, $got->data());

        $list = $this->http('GET', $base, $admin['secret'], query: ['q' => 'Produ']);
        self::assertSame([$id], array_column($list->data()['data'], 'id'));
        $this->assertMatchesResponseSchema('ses_connections.list', 200, $list->data());

        $updated = $this->http('PATCH', "$base/$id", $admin['secret'], ['name' => 'Main', 'paused' => true], ['If-Match' => $got->headers['ETag']]);
        self::assertSame(200, $updated->status, $updated->body);
        self::assertSame(['Main', true, 'paused'], [$updated->data()['name'], $updated->data()['paused'], $updated->data()['state']]);
        $this->assertMatchesResponseSchema('ses_connections.update', 200, $updated->data());

        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::callerIdentity());
        $this->aws->expect(SesApi::SES, 'GetAccount', RecordingSesClient::account(false, true, 50000, 14.0, 7));
        $checked = $this->http('POST', "$base/$id/check", $admin['secret']);
        self::assertSame(200, $checked->status, $checked->body);
        $this->assertMatchesResponseSchema('ses_connections.check', 200, $checked->data());
        self::assertSame(['paused', 50000], [$checked->data()['state'], $checked->data()['quota']['max_24h_send']], 'Checks go on while paused.');
        self::assertSame($updated->data()['version'], $checked->data()['version'], 'A check is not an edit: the version stays.');

        $deleted = $this->http('DELETE', "$base/$id", $admin['secret']);
        self::assertSame(200, $deleted->status);
        self::assertNotNull($deleted->data()['deleted_at']);
        $this->assertMatchesResponseSchema('ses_connections.delete', 200, $deleted->data());
        self::assertSame([], array_column($this->http('GET', $base, $admin['secret'])->data()['data'], 'id'));
        self::assertSame([$id], array_column($this->http('GET', $base, $admin['secret'], query: ['state' => 'deleted'])->data()['data'], 'id'));

        $restored = $this->http('POST', "$base/$id/restore", $admin['secret']);
        self::assertSame(200, $restored->status);
        $this->assertMatchesResponseSchema('ses_connections.restore', 200, $restored->data());
        self::assertSame([null, true], [$restored->data()['deleted_at'], $restored->data()['has_secret']]);

        $this->http('DELETE', "$base/$id", $admin['secret']);
        $preview = $this->http('POST', "$base/$id/permanent-delete/preview", $admin['secret']);
        self::assertSame(200, $preview->status);
        $this->assertMatchesResponseSchema('ses_connections.permanent_delete_preview', 200, $preview->data());
        self::assertSame(['ses_quota_sample' => 2, 'aws_access_key' => 1], array_column($preview->data()['will_delete'], 'count', 'type'));
        $gone = $this->http('DELETE', "$base/$id/permanent", $admin['secret'], headers: ['Mailkern-Confirm' => $preview->data()['confirm_token']]);
        self::assertSame(204, $gone->status, $gone->body);
        $missing = $this->http('GET', "$base/$id", $admin['secret']);
        self::assertSame(404, $missing->status);
        $this->assertMatchesResponseSchema('ses_connections.get', 404, $missing->data());
    }

    public function testRefusalsMatchTheContract(): void
    {
        $tenant = $this->tenant();
        $base = "/v1/tenants/{$tenant->publicId}/ses-connections";
        $admin = $this->key($tenant, Scope::ALL, 'Admin key');
        $reader = $this->key($tenant, [Scope::SES_CONNECTIONS_READ], 'Reader');

        self::assertSame(401, $this->http('GET', $base)->status);
        self::assertSame(401, $this->http('GET', $base, 'mk_live_not-a-key')->status);

        $noScope = $this->http('POST', $base, $reader['secret'], ['region' => 'eu-west-1']);
        self::assertSame([403, 'missing_scope'], [$noScope->status, $noScope->data()['code']]);
        $this->assertMatchesResponseSchema('ses_connections.create', 403, $noScope->data());

        $badRegion = $this->http('POST', $base, $admin['secret'], ['region' => 'mars-north-1']);
        self::assertSame(422, $badRegion->status);
        self::assertContains('/region', array_column($badRegion->data()['errors'], 'pointer'), $badRegion->body);
        $this->assertMatchesResponseSchema('ses_connections.create', 422, $badRegion->data());
        $halfKey = $this->http('POST', $base, $admin['secret'], ['region' => 'eu-west-1', 'access_key_id' => self::KEY]);
        self::assertSame([422, '/secret_access_key'], [$halfKey->status, $halfKey->data()['errors'][0]['pointer'] ?? null], $halfKey->body);

        $created = $this->http('POST', $base, $admin['secret'], ['name' => 'Main', 'region' => 'eu-west-1']);
        self::assertSame([201, 'pending_credentials'], [$created->status, $created->data()['state']]);
        $id = $created->data()['id'];
        $taken = $this->http('POST', $base, $admin['secret'], ['name' => 'Main', 'region' => 'us-east-1']);
        self::assertSame([422, 'taken'], [$taken->status, $taken->data()['errors'][0]['code'] ?? null]);

        $noVersion = $this->http('PATCH', "$base/$id", $admin['secret'], ['name' => 'x']);
        self::assertSame(428, $noVersion->status);
        $this->assertMatchesResponseSchema('ses_connections.update', 428, $noVersion->data());
        $badVersion = $this->http('PATCH', "$base/$id", $admin['secret'], ['name' => 'x'], ['If-Match' => '"v9"']);
        self::assertSame(412, $badVersion->status);
        $this->assertMatchesResponseSchema('ses_connections.update', 412, $badVersion->data());

        self::assertSame(404, $this->http('GET', "$base/conn_00000000000000000000000000", $admin['secret'])->status);
        self::assertSame(404, $this->http('POST', "$base/conn_00000000000000000000000000/check", $admin['secret'])->status);

        $notDeleted = $this->http('POST', "$base/$id/restore", $admin['secret']);
        self::assertSame([409, 'not_deleted'], [$notDeleted->status, $notDeleted->data()['code']]);
        $this->assertMatchesResponseSchema('ses_connections.restore', 409, $notDeleted->data());
        $notDeletedPreview = $this->http('POST', "$base/$id/permanent-delete/preview", $admin['secret']);
        self::assertSame([409, 'not_deleted'], [$notDeletedPreview->status, $notDeletedPreview->data()['code']]);

        $this->http('DELETE', "$base/$id", $admin['secret']);
        $deletedCheck = $this->http('POST', "$base/$id/check", $admin['secret']);
        self::assertSame([409, 'deleted'], [$deletedCheck->status, $deletedCheck->data()['code']]);
        $this->assertMatchesResponseSchema('ses_connections.check', 409, $deletedCheck->data());
        $deletedEdit = $this->http('PATCH', "$base/$id", $admin['secret'], ['name' => 'x'], ['If-Match' => '"v1"']);
        self::assertSame([409, 'deleted'], [$deletedEdit->status, $deletedEdit->data()['code']]);

        $noToken = $this->http('DELETE', "$base/$id/permanent", $admin['secret']);
        self::assertSame([428, 'confirmation_required'], [$noToken->status, $noToken->data()['code']]);
        $this->assertMatchesResponseSchema('ses_connections.delete_permanently', 428, $noToken->data());

        // What would be deleted changes after the preview: the token no longer fits.
        $preview = $this->http('POST', "$base/$id/permanent-delete/preview", $admin['secret'])->data();
        $connection = $this->services->sesConnectionRepository()->find($id, $tenant->id);
        self::assertNotNull($connection);
        $this->services->sesConnectionRepository()->addQuotaSample($connection, ['sandbox' => true, 'sending_enabled' => true, 'max_24h_send' => 200, 'max_send_rate' => 1.0, 'sent_last_24h' => 0]);
        $stale = $this->http('DELETE', "$base/$id/permanent", $admin['secret'], headers: ['Mailkern-Confirm' => $preview['confirm_token']]);
        self::assertSame([409, 'preview_stale'], [$stale->status, $stale->data()['code']]);
        $this->assertMatchesResponseSchema('ses_connections.delete_permanently', 409, $stale->data());

        $this->services->tenantService()->delete($this->operatorActor(), $tenant->publicId);
        $op = $this->operatorSession();
        $parent = $this->httpAs($op, 'POST', $base, ['region' => 'eu-west-1']);
        self::assertSame([409, 'parent_deleted'], [$parent->status, $parent->data()['code']]);
        $this->assertMatchesResponseSchema('ses_connections.create', 409, $parent->data());
    }

    public function testTheSecretNeverAppearsInAnyResponseLogOrAuditEvent(): void
    {
        $log = fopen('php://memory', 'w+b');
        $this->services->useLogger(new Logger('debug', $log));
        $tenant = $this->tenant();
        $admin = $this->key($tenant, Scope::ALL, 'Admin key');
        $base = "/v1/tenants/{$tenant->publicId}/ses-connections";
        $newSecret = 'Second+Secret/Access+Key+0099xyz';
        $bodies = [];

        $this->aws->expectWorkingKey();
        $created = $this->http('POST', $base, $admin['secret'], ['region' => 'eu-west-1', 'access_key_id' => self::KEY, 'secret_access_key' => self::SECRET]);
        $id = $created->data()['id'];
        $bodies[] = $created->body;
        $bodies[] = $this->http('GET', "$base/$id", $admin['secret'])->body;
        $bodies[] = $this->http('GET', $base, $admin['secret'])->body;
        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', RecordingSesClient::error('InvalidClientTokenId', 403, 'The security token included in the request is invalid'));
        $updated = $this->http('PATCH', "$base/$id", $admin['secret'], ['access_key_id' => 'AKIASECONDKEY0000001', 'secret_access_key' => $newSecret], ['If-Match' => $created->headers['ETag']]);
        self::assertSame(['credentials_invalid', 'AKIASECONDKEY0000001'], [$updated->data()['state'], $updated->data()['access_key_id']]);
        $bodies[] = $updated->body;
        $bodies[] = $this->http('POST', $base, $admin['secret'], ['region' => 'eu-west-1', 'access_key_id' => self::KEY, 'secret_access_key' => 'has a space ' . self::SECRET])->body;
        // A bug while the key is in use: the failure is logged, the secret is not.
        $this->aws->expect(SesApi::STS, 'GetCallerIdentity', static fn (): array => throw new \RuntimeException('a bug while the key was in use'));
        $failed = $this->http('POST', $base, $admin['secret'], ['name' => 'Crashing', 'region' => 'eu-west-1', 'access_key_id' => self::KEY, 'secret_access_key' => self::SECRET]);
        self::assertSame(500, $failed->status);
        $bodies[] = $failed->body;
        $bodies[] = $this->http('GET', '/v1/audit-events', $admin['secret'], query: ['limit' => 100])->body;

        rewind($log);
        $logged = (string) stream_get_contents($log);
        self::assertStringContainsString('a bug while the key was in use', $logged, 'The failure was logged.');
        $stored = implode("\n", array_map(static fn (array $r): string => json_encode($r) ?: '', $this->db->rows('SELECT * FROM audit_events')));
        foreach ([self::SECRET, $newSecret, 'has a space'] as $secret) {
            foreach ($bodies as $body) {
                self::assertStringNotContainsString($secret, $body);
            }
            self::assertStringNotContainsString($secret, $logged);
            self::assertStringNotContainsString($secret, $stored);
        }
        self::assertStringNotContainsString(self::SECRET, (string) $this->db->value('SELECT secret_access_key_encrypted FROM ses_connections WHERE public_id = ?', [$id]));
        self::assertSame($newSecret, $this->aws->calls[5]['secret'], 'AWS, and only AWS, saw the new secret.');
    }
}
