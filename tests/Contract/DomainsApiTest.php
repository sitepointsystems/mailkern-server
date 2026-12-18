<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;

/** /v1/tenants/{tenant}/domains over HTTP, driven by a tenant's own API key, against a recorded AWS and a fake DNS. */
final class DomainsApiTest extends AppTestCase
{
    private RecordingSesClient $aws;
    private FakeDnsResolver $dns;

    protected function setUp(): void
    {
        parent::setUp();
        $this->aws = new RecordingSesClient();
        $this->dns = new FakeDnsResolver();
        $this->services->useSesApis($this->aws);
        $this->services->useDnsResolver($this->dns);
    }

    protected function tearDown(): void
    {
        self::assertSame([], $this->aws->pending(), 'Every expected AWS call was made.');
        parent::tearDown();
    }

    /** @return array{0: string, 1: string} the connection's id and the admin key's secret */
    private function connected(Tenant $tenant): array
    {
        $admin = $this->key($tenant, Scope::ALL, 'Admin key');
        $this->aws->expectWorkingKey();
        $connection = $this->http('POST', "/v1/tenants/{$tenant->publicId}/ses-connections", $admin['secret'], ['name' => 'Production', 'region' => 'eu-west-1', 'access_key_id' => 'AKIAIOSFODNN7EXAMPLE', 'secret_access_key' => 'Contract+Test/Secret+Access+Key+0042']);
        self::assertSame(201, $connection->status, $connection->body);
        return [$connection->data()['id'], $admin['secret']];
    }

    public function testAKeyManagesTheDomainsOfItsTenantThroughTheWholeLifecycle(): void
    {
        $tenant = $this->tenant();
        [$connection, $admin] = $this->connected($tenant);
        $base = "/v1/tenants/{$tenant->publicId}/domains";

        $this->aws->expectNewIdentity('example.com');
        $created = $this->http('POST', $base, $admin, ['domain' => 'Example.com', 'ses_connection_id' => $connection]);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('domains.create', 201, $created->data());
        self::assertSame('"v1"', $created->headers['ETag']);
        $id = $created->data()['id'];
        self::assertStringStartsWith('dom_', $id);
        self::assertSame(['example.com', 'verifying', 'Production', 'mail.example.com', 'eu-west-1'], [$created->data()['domain'], $created->data()['state'], $created->data()['ses_connection_name'], $created->data()['mail_from_domain'], $created->data()['region']]);
        $records = $created->data()['records'];
        self::assertCount(6, $records);
        $token = RecordingSesClient::dkimTokens('example.com')[0];
        self::assertSame(['dkim', 'CNAME', "$token._domainkey.example.com", "$token.dkim.amazonses.com", true, 'missing'], [$records[0]['purpose'], $records[0]['type'], $records[0]['name'], $records[0]['value'], $records[0]['required'], $records[0]['status']]);

        $got = $this->http('GET', "$base/$id", $admin);
        self::assertSame(200, $got->status);
        $this->assertMatchesResponseSchema('domains.get', 200, $got->data());

        $list = $this->http('GET', $base, $admin, query: ['q' => 'exam']);
        self::assertSame([$id], array_column($list->data()['data'], 'id'));
        self::assertCount(6, $list->data()['data'][0]['records'], 'Lists carry the records too.');
        $this->assertMatchesResponseSchema('domains.list', 200, $list->data());

        $this->dns->publishDomain('example.com', null, 'bounce.example.com');
        $this->aws->expect(SesApi::SES, 'GetEmailIdentity', RecordingSesClient::identity('example.com', 'SUCCESS', null, 'mail.example.com', 'SUCCESS'));
        $this->aws->expect(SesApi::SES, 'PutEmailIdentityMailFromAttributes', []);
        $updated = $this->http('PATCH', "$base/$id", $admin, ['mail_from_domain' => 'bounce.example.com'], ['If-Match' => $got->headers['ETag']]);
        self::assertSame(200, $updated->status, $updated->body);
        $this->assertMatchesResponseSchema('domains.update', 200, $updated->data());
        self::assertSame(['bounce.example.com', 'verified', 2], [$updated->data()['mail_from_domain'], $updated->data()['state'], $updated->data()['version']]);

        $this->aws->expect(SesApi::SES, 'GetEmailIdentity', RecordingSesClient::identity('example.com', 'SUCCESS', null, 'bounce.example.com', 'SUCCESS'));
        $checked = $this->http('POST', "$base/$id/check", $admin);
        self::assertSame(200, $checked->status, $checked->body);
        $this->assertMatchesResponseSchema('domains.check', 200, $checked->data());
        self::assertSame(['verified', 2, 'success'], [$checked->data()['state'], $checked->data()['version'], $checked->data()['mail_from_status']], 'A check is not an edit: the version stays.');
        self::assertSame(['found'], array_values(array_unique(array_column($checked->data()['records'], 'status'))));

        $deleted = $this->http('DELETE', "$base/$id", $admin);
        self::assertSame(200, $deleted->status);
        $this->assertMatchesResponseSchema('domains.delete', 200, $deleted->data());
        self::assertSame([], array_column($this->http('GET', $base, $admin)->data()['data'], 'id'));
        self::assertSame([$id], array_column($this->http('GET', $base, $admin, query: ['state' => 'deleted'])->data()['data'], 'id'));

        $restored = $this->http('POST', "$base/$id/restore", $admin);
        self::assertSame(200, $restored->status);
        $this->assertMatchesResponseSchema('domains.restore', 200, $restored->data());
        self::assertSame([null, 'verified'], [$restored->data()['deleted_at'], $restored->data()['state']]);

        $this->http('DELETE', "$base/$id", $admin);
        $preview = $this->http('POST', "$base/$id/permanent-delete/preview", $admin);
        self::assertSame(200, $preview->status);
        $this->assertMatchesResponseSchema('domains.permanent_delete_preview', 200, $preview->data());
        self::assertSame(['dns_record' => 6], array_column($preview->data()['will_delete'], 'count', 'type'));
        self::assertSame(['api_key_domain' => 0, 'message' => 0], array_column($preview->data()['will_detach'], 'count', 'type'));
        $gone = $this->http('DELETE', "$base/$id/permanent", $admin, headers: ['Mailkern-Confirm' => $preview->data()['confirm_token']]);
        self::assertSame(204, $gone->status, $gone->body);
        $missing = $this->http('GET', "$base/$id", $admin);
        self::assertSame(404, $missing->status);
        $this->assertMatchesResponseSchema('domains.get', 404, $missing->data());
    }

    public function testRefusalsMatchTheContract(): void
    {
        $tenant = $this->tenant();
        [$connection, $admin] = $this->connected($tenant);
        $base = "/v1/tenants/{$tenant->publicId}/domains";
        $reader = $this->key($tenant, [Scope::DOMAINS_READ], 'Reader');

        self::assertSame(401, $this->http('GET', $base)->status);
        $noScope = $this->http('POST', $base, $reader['secret'], ['domain' => 'example.com', 'ses_connection_id' => $connection]);
        self::assertSame([403, 'missing_scope'], [$noScope->status, $noScope->data()['code']]);
        $this->assertMatchesResponseSchema('domains.create', 403, $noScope->data());
        self::assertSame(200, $this->http('GET', $base, $reader['secret'])->status);

        $bad = $this->http('POST', $base, $admin, ['domain' => 'news@example.com', 'ses_connection_id' => $connection]);
        self::assertSame([422, '/domain', 'format'], [$bad->status, $bad->data()['errors'][0]['pointer'] ?? null, $bad->data()['errors'][0]['code'] ?? null], $bad->body);
        $this->assertMatchesResponseSchema('domains.create', 422, $bad->data());
        $unknown = $this->http('POST', $base, $admin, ['domain' => 'example.com', 'ses_connection_id' => 'conn_00000000000000000000000000']);
        self::assertSame([422, '/ses_connection_id', 'not_found'], [$unknown->status, $unknown->data()['errors'][0]['pointer'] ?? null, $unknown->data()['errors'][0]['code'] ?? null]);
        $notSubdomain = $this->http('POST', $base, $admin, ['domain' => 'example.com', 'ses_connection_id' => $connection, 'mail_from_domain' => 'mail.example.net']);
        self::assertSame([422, 'not_subdomain'], [$notSubdomain->status, $notSubdomain->data()['errors'][0]['code'] ?? null]);

        $this->aws->expectNewIdentity('example.com');
        $created = $this->http('POST', $base, $admin, ['domain' => 'example.com', 'ses_connection_id' => $connection]);
        $id = $created->data()['id'];
        $taken = $this->http('POST', $base, $admin, ['domain' => 'example.com', 'ses_connection_id' => $connection]);
        self::assertSame([422, 'taken'], [$taken->status, $taken->data()['errors'][0]['code'] ?? null]);

        $noVersion = $this->http('PATCH', "$base/$id", $admin, ['mail_from_domain' => null]);
        self::assertSame(428, $noVersion->status);
        $this->assertMatchesResponseSchema('domains.update', 428, $noVersion->data());
        $badVersion = $this->http('PATCH', "$base/$id", $admin, ['mail_from_domain' => null], ['If-Match' => '"v9"']);
        self::assertSame(412, $badVersion->status);
        $this->assertMatchesResponseSchema('domains.update', 412, $badVersion->data());
        $rename = $this->http('PATCH', "$base/$id", $admin, ['domain' => 'example.org'], ['If-Match' => '"v1"']);
        self::assertSame(422, $rename->status, 'The domain name is fixed.');

        self::assertSame(404, $this->http('GET', "$base/dom_00000000000000000000000000", $admin)->status);
        self::assertSame(404, $this->http('POST', "$base/dom_00000000000000000000000000/check", $admin)->status);
        $notDeleted = $this->http('POST', "$base/$id/restore", $admin);
        self::assertSame([409, 'not_deleted'], [$notDeleted->status, $notDeleted->data()['code']]);
        $this->assertMatchesResponseSchema('domains.restore', 409, $notDeleted->data());

        $this->http('DELETE', "/v1/tenants/{$tenant->publicId}/ses-connections/$connection", $admin);
        $parentCheck = $this->http('POST', "$base/$id/check", $admin);
        self::assertSame([409, 'parent_deleted'], [$parentCheck->status, $parentCheck->data()['code']]);
        $this->assertMatchesResponseSchema('domains.check', 409, $parentCheck->data());
        $parentCreate = $this->http('POST', $base, $admin, ['domain' => 'example.org', 'ses_connection_id' => $connection]);
        self::assertSame([409, 'parent_deleted'], [$parentCreate->status, $parentCreate->data()['code']]);
        $this->assertMatchesResponseSchema('domains.create', 409, $parentCreate->data());

        $this->http('DELETE', "$base/$id", $admin);
        $noToken = $this->http('DELETE', "$base/$id/permanent", $admin);
        self::assertSame([428, 'confirmation_required'], [$noToken->status, $noToken->data()['code']]);
        $this->assertMatchesResponseSchema('domains.delete_permanently', 428, $noToken->data());

        // A key restricted to the domain after the preview: what would be detached changed, so the token is stale.
        $preview = $this->http('POST', "$base/$id/permanent-delete/preview", $admin)->data();
        $this->db->insert('api_key_domains', ['tenant_id' => $tenant->id, 'api_key_id' => (int) $this->db->value("SELECT id FROM api_keys WHERE name = 'Reader'"), 'sending_domain_id' => (int) $this->db->value('SELECT id FROM sending_domains WHERE public_id = ?', [$id])]);
        $stale = $this->http('DELETE', "$base/$id/permanent", $admin, headers: ['Mailkern-Confirm' => $preview['confirm_token']]);
        self::assertSame([409, 'preview_stale'], [$stale->status, $stale->data()['code']]);
        $this->assertMatchesResponseSchema('domains.delete_permanently', 409, $stale->data());
    }

    public function testAnApiKeyCarriesItsDomainRestriction(): void
    {
        $tenant = $this->tenant();
        [$connection, $admin] = $this->connected($tenant);
        $this->aws->expectNewIdentity('example.com');
        $domain = $this->http('POST', "/v1/tenants/{$tenant->publicId}/domains", $admin, ['domain' => 'example.com', 'ses_connection_id' => $connection])->data()['id'];
        $keys = "/v1/tenants/{$tenant->publicId}/api-keys";

        $restricted = $this->http('POST', $keys, $admin, ['name' => 'Newsletter', 'domains' => [$domain]]);
        self::assertSame(201, $restricted->status, $restricted->body);
        $this->assertMatchesResponseSchema('api_keys.create', 201, $restricted->data());
        self::assertSame([$domain], $restricted->data()['api_key']['domains']);
        $free = $this->http('POST', $keys, $admin, ['name' => 'Everything']);
        self::assertNull($free->data()['api_key']['domains']);

        $id = $restricted->data()['api_key']['id'];
        $lifted = $this->http('PATCH', "$keys/$id", $admin, ['domains' => null], ['If-Match' => '"v1"']);
        self::assertSame([200, null, 2], [$lifted->status, $lifted->data()['domains'], $lifted->data()['version']], $lifted->body);
        $this->assertMatchesResponseSchema('api_keys.update', 200, $lifted->data());
        $foreign = $this->http('PATCH', "$keys/$id", $admin, ['domains' => ['dom_00000000000000000000000000']], ['If-Match' => '"v2"']);
        self::assertSame([422, '/domains/0', 'not_found'], [$foreign->status, $foreign->data()['errors'][0]['pointer'] ?? null, $foreign->data()['errors'][0]['code'] ?? null]);
    }
}
