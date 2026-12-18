<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Http\Response;
use Mailkern\MailServer\Import\Microsoft365App;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeMailImportSource;
use Mailkern\Tests\Fakes\FakeMicrosoftDeviceCode;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The Microsoft 365 app of a tenant over HTTP and MCP (#1095): owners only; set, changed and taken away by version, each
 * audited with both IDs; tested against Microsoft (a fake) with the likely cause of a refusal; used by the tenant's own
 * next import and by no other tenant's; and kept by an import under way whatever is set later.
 */
final class ImportSettingsApiTest extends AppTestCase
{
    private const string APP = '11111111-2222-3333-4444-555555555555';
    private const string DIRECTORY = 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee';
    private const string OTHER_APP = '66666666-7777-8888-9999-000000000000';

    private FakeMailImportSource $source;
    private FakeMicrosoftDeviceCode $microsoft;

    protected function setUp(): void
    {
        parent::setUp();
        $this->source = new FakeMailImportSource($this->clock);
        $this->services->useMailImportSources(FakeMailImportSource::sources($this->source));
        $this->microsoft = new FakeMicrosoftDeviceCode();
        $this->microsoft->apps = [self::APP => self::DIRECTORY];
        $this->services->useMicrosoftDeviceCode($this->microsoft);
    }

    public function testSetChangedAndTakenAwayByVersionAndAudited(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->importKey($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/import-settings";

        $none = $this->http('GET', $path, $secret);
        $this->assertMatchesResponseSchema('import_settings.get', 200, $none->data());
        self::assertSame(['object' => 'import_settings', 'tenant_id' => $tenant->publicId, 'microsoft_365' => null, 'microsoft_365_from' => 'installation', 'version' => 0, 'updated_at' => null, 'updated_by' => null], $none->data());
        self::assertSame('"v0"', $none->headers['ETag'] ?? null);

        self::assertSame([428, 'version_required'], $this->answer($this->http('PATCH', $path, $secret, ['microsoft_365' => ['client_id' => self::APP]])));
        // capitals and spaces, as copied, are taken; what is kept is the plain form
        $set = $this->put($path, $secret, 0, ['client_id' => ' ' . strtoupper(self::APP) . ' ', 'tenant' => strtoupper(self::DIRECTORY)]);
        self::assertSame(200, $set->status, $set->body);
        $this->assertMatchesResponseSchema('import_settings.update', 200, $set->data());
        self::assertSame([['client_id' => self::APP, 'tenant' => self::DIRECTORY], 'tenant', 1], [$set->data()['microsoft_365'], $set->data()['microsoft_365_from'], $set->data()['version']]);
        self::assertSame($set->data(), $this->http('GET', $path, $secret)->data());

        // the same again changes nothing; an old version is refused
        self::assertSame(1, $this->put($path, $secret, 1, ['client_id' => self::APP, 'tenant' => self::DIRECTORY])->data()['version']);
        self::assertSame(412, $this->put($path, $secret, 0, ['client_id' => self::OTHER_APP])->status);

        $changed = $this->put($path, $secret, 1, ['client_id' => self::OTHER_APP, 'tenant' => '']);
        self::assertSame([['client_id' => self::OTHER_APP, 'tenant' => null], 2], [$changed->data()['microsoft_365'], $changed->data()['version']]);
        $gone = $this->put($path, $secret, 2, null);
        self::assertSame([null, 'installation', 3], [$gone->data()['microsoft_365'], $gone->data()['microsoft_365_from'], $gone->data()['version']]);
        $this->assertMatchesResponseSchema('import_settings.update', 200, $gone->data());

        $mine = ['client_id' => self::APP, 'tenant' => self::DIRECTORY];
        $other = ['client_id' => self::OTHER_APP, 'tenant' => null];
        $audit = array_map(static fn (array $row): array => [$row['action'], json_decode((string) $row['detail'], true)], $this->db->rows("SELECT action, detail FROM audit_events WHERE tenant_id = ? AND action LIKE 'import_settings.%' ORDER BY id", [$tenant->id]));
        self::assertSame(['import_settings.microsoft_365_set', 'import_settings.microsoft_365_changed', 'import_settings.microsoft_365_removed'], array_column($audit, 0));
        self::assertEquals([['before' => null, 'after' => $mine], ['before' => $mine, 'after' => $other], ['before' => $other, 'after' => null]], array_column($audit, 1));
        self::assertSame([], $this->microsoft->asked, 'setting it asks Microsoft nothing');
    }

    public function testWhatIsNotAnAppIsNamedByField(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->importKey($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/import-settings";
        $wrong = [
            '/client_id' => [['tenant' => self::DIRECTORY], ['client_id' => ''], ['client_id' => 'my app'], ['client_id' => self::APP . '0'], ['client_id' => self::APP . "\n" . self::APP]],
            '/tenant' => [['client_id' => self::APP, 'tenant' => 'a b'], ['client_id' => self::APP, 'tenant' => '../common'], ['client_id' => self::APP, 'tenant' => 'example.com/x?y#z'], ['client_id' => self::APP, 'tenant' => '-example.com']],
        ];
        foreach ($wrong as $pointer => $apps) {
            foreach ($apps as $app) {
                $set = $this->put($path, $secret, 0, $app);
                self::assertSame([422, ["/microsoft_365$pointer"]], [$set->status, array_column($set->data()['errors'] ?? [], 'pointer')], json_encode($app) . $set->body);
                $this->assertMatchesResponseSchema('import_settings.update', 422, $set->data());
                $tested = $this->http('POST', "$path/microsoft-365/test", $secret, ['microsoft_365' => $app]);
                self::assertSame([422, ["/microsoft_365$pointer"]], [$tested->status, array_column($tested->data()['errors'] ?? [], 'pointer')], json_encode($app) . $tested->body);
            }
        }
        self::assertSame(422, $this->http('PATCH', $path, $secret, new \stdClass(), ['If-Match' => '"v0"'])->status);
        self::assertSame(422, $this->put($path, $secret, 0, ['client_id' => self::APP, 'client_secret' => 'x'])->status, 'there is no secret to give');
        self::assertSame([], $this->microsoft->asked, 'nothing that is not an app is asked of Microsoft');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenant_import_settings'));
    }

    public function testTheTestNamesTheLikelyCause(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->importKey($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/import-settings/microsoft-365/test";
        $test = function (array $app) use ($path, $secret): array {
            $r = $this->http('POST', $path, $secret, ['microsoft_365' => $app]);
            self::assertSame(200, $r->status, $r->body);
            $this->assertMatchesResponseSchema('import_settings.test_app', 200, $r->data());
            self::assertStringNotContainsString(FakeMicrosoftDeviceCode::DEVICE_CODE, $r->body);
            self::assertStringNotContainsString('ABCD-EFGH', $r->body);
            self::assertStringNotContainsString('Trace ID', $r->body);
            return $r->data();
        };

        $ok = $test(['client_id' => self::APP, 'tenant' => self::DIRECTORY]);
        self::assertSame([true, 'ok', null, null], [$ok['ok'], $ok['result'], $ok['microsoft_code'], $ok['microsoft_message']]);

        $alone = $test(['client_id' => self::APP]);
        self::assertSame([false, 'tenant_needed', 'AADSTS50059'], [$alone['ok'], $alone['result'], $alone['microsoft_code']]);
        self::assertStringContainsString('Directory (tenant) ID', $alone['message']);
        self::assertSame('No tenant-identifying information found in either the request or implied by any provided credentials.', $alone['microsoft_message']);

        $unknown = $test(['client_id' => self::OTHER_APP, 'tenant' => self::DIRECTORY]);
        self::assertSame([false, 'app_not_found', 'AADSTS700016'], [$unknown['ok'], $unknown['result'], $unknown['microsoft_code']]);
        self::assertStringContainsString('Application (client) ID', $unknown['message']);

        self::assertSame('tenant_not_found', $test(['client_id' => self::APP, 'tenant' => 'nowhere.example'])['result']);

        // any other refusal is told in Microsoft's words
        $this->microsoft->answer = FakeMicrosoftDeviceCode::refusal(53003, "Access has been blocked by Conditional Access policies.\r\nAsk your administrator.");
        $other = $test(['client_id' => self::APP, 'tenant' => self::DIRECTORY]);
        self::assertSame(['refused', 'AADSTS53003', 'Access has been blocked by Conditional Access policies. Ask your administrator.'], [$other['result'], $other['microsoft_code'], $other['microsoft_message']]);

        // Microsoft in trouble is no verdict on the app
        foreach ([['status' => 503, 'body' => []], ['status' => 429, 'body' => ['error' => 'temporarily_unavailable']], ['status' => 200, 'body' => []], ['status' => 302, 'body' => []]] as $answer) {
            $this->microsoft->answer = $answer;
            $r = $this->http('POST', $path, $secret, ['microsoft_365' => ['client_id' => self::APP]]);
            self::assertSame([503, 'source_unreachable'], $this->answer($r), json_encode($answer));
            $this->assertMatchesResponseSchema('import_settings.test_app', 503, $r->data());
        }
        $this->microsoft->down = true;
        self::assertSame([503, 'source_unreachable'], $this->answer($this->http('POST', $path, $secret, ['microsoft_365' => ['client_id' => self::APP]])));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenant_import_settings'), 'a test saves nothing');
    }

    public function testTheTestIsCountedWithTheTenantsOtherChecks(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->importKey($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/import-settings/microsoft-365/test";
        $this->services->useOutboundProbeLimits(1, 100);
        self::assertSame(200, $this->http('POST', $path, $secret, ['microsoft_365' => ['client_id' => self::APP]])->status);
        $r = $this->http('POST', $path, $secret, ['microsoft_365' => ['client_id' => self::APP]]);
        self::assertSame([429, 'probe_limit'], $this->answer($r));
        $this->assertMatchesResponseSchema('import_settings.test_app', 429, $r->data());
        self::assertCount(1, $this->microsoft->asked);
    }

    public function testOnlyOwnersAndNamedKeysOfTheTenant(): void
    {
        $tenant = $this->tenant('Mail Co');
        $path = "/v1/tenants/{$tenant->publicId}/import-settings";
        $body = ['microsoft_365' => ['client_id' => self::APP, 'tenant' => self::DIRECTORY]];
        $calls = fn (\Closure $http): array => [
            $this->answer($http('GET', $path, null)),
            $this->answer($http('PATCH', $path, $body)),
            $this->answer($http('POST', "$path/microsoft-365/test", $body)),
        ];
        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($tenant, $role));
            self::assertSame(array_fill(0, 3, [403, 'missing_scope']), $calls(fn (string $m, string $p, ?array $b): Response => $this->httpAs($session, $m, $p, $b, ['If-Match' => '"v0"'])), $role);
        }
        $reader = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ], 'Import reader')['secret'];
        self::assertSame(200, $this->http('GET', $path, $reader)->status);
        self::assertSame([403, 'missing_scope'], $this->answer($this->put($path, $reader, 0, $body['microsoft_365'])));
        self::assertSame([403, 'missing_scope'], $this->answer($this->http('POST', "$path/microsoft-365/test", $reader, $body)));
        $stranger = $this->importKey($this->tenant('Other Co'));
        foreach ($calls(fn (string $m, string $p, ?array $b): Response => $this->http($m, $p, $stranger, $b, ['If-Match' => '"v0"'])) as [$status]) {
            self::assertSame(404, $status);
        }
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenant_import_settings'));
        self::assertSame([], $this->microsoft->asked);

        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@mail-co.example'));
        self::assertSame(200, $this->httpAs($owner, 'PATCH', $path, $body, ['If-Match' => '"v0"'])->status);
    }

    public function testAnImportUsesItsTenantsAppAndKeepsIt(): void
    {
        [$one, $two] = [$this->tenant('One Co'), $this->tenant('Two Co')];
        [$first, $second] = [$this->mailbox($one, 'a@one.example.com', 'one.example.com'), $this->mailbox($one, 'b@one.example.com')];
        $theirs = $this->mailbox($two, 'a@two.example.com', 'two.example.com');
        $actor = $this->operatorActor();
        $imports = $this->services->mailboxImportService();
        $mine = new Microsoft365App(self::APP, self::DIRECTORY);
        $path = "/v1/tenants/{$one->publicId}/import-settings";
        $secret = $this->importKey($one);
        self::assertSame(200, $this->put($path, $secret, 0, $mine->toArray())->status);

        // the owner's app, with no restart of anything; the other tenant has none, and gets the mail server's
        $started = $imports->create($actor, $one->publicId, $first, ['source' => 'microsoft_365']);
        $other = $imports->create($actor, $two->publicId, $theirs, ['source' => 'microsoft_365']);
        self::assertEquals(['FAKE-0001' => $mine, 'FAKE-0002' => null], $this->source->apps);

        // changed while the first waits for its sign-in: its poll, and the engine after it, still use the first app
        self::assertSame(200, $this->put($path, $secret, 1, ['client_id' => self::OTHER_APP])->status);
        $imports->create($actor, $one->publicId, $second, ['source' => 'microsoft_365']);
        self::assertEquals(new Microsoft365App(self::OTHER_APP, null), $this->source->apps['FAKE-0003']);
        foreach (['FAKE-0001', 'FAKE-0002', 'FAKE-0003'] as $code) {
            $this->source->approve($code, 'refresh-token-never-shown', 'person@source.example');
        }
        self::assertSame(3, $imports->checkSignIns()['signed_in']);
        self::assertEquals([$mine, null, new Microsoft365App(self::OTHER_APP, null)], $this->source->polledApps);

        // taken away altogether: the imports under way keep theirs
        self::assertSame(200, $this->put($path, $secret, 2, null)->status);
        $queue = array_column($imports->runnable(), null, 'id');
        self::assertSame(['client_id' => self::APP, 'tenant' => self::DIRECTORY], $queue[$started->publicId]['app'] ?? null);
        self::assertArrayNotHasKey('app', $queue[$other->publicId]);

        // a child tenant does not take its parent's app
        self::assertSame(200, $this->put($path, $secret, 3, $mine->toArray())->status);
        $child = $this->services->tenantService()->createChild($actor, $one->publicId, ['name' => 'Child']);
        self::assertNull($this->services->importSettingsService()->get($actor, $child->publicId)->microsoft365);
    }

    public function testADeletedTenantKeepsItsSettingsAsTheyAre(): void
    {
        $tenant = $this->tenant('Mail Co');
        $session = $this->operatorSession();
        $path = "/v1/tenants/{$tenant->publicId}/import-settings";
        $this->services->tenantService()->delete($this->operatorActor(), $tenant->publicId);
        self::assertSame([409, 'parent_deleted'], $this->answer($this->httpAs($session, 'PATCH', $path, ['microsoft_365' => ['client_id' => self::APP]], ['If-Match' => '"v0"'])));
    }

    public function testOverMcp(): void
    {
        $tenant = $this->tenant('Mail Co');
        $actor = $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['actor'];
        $call = fn (string $tool, array $arguments): array => $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $tool, 'arguments' => ['tenant' => $tenant->publicId] + $arguments]], $actor)['result'];
        $app = ['client_id' => self::APP, 'tenant' => self::DIRECTORY];
        self::assertTrue($call('import_settings_test_app', ['microsoft_365' => $app])['structuredContent']['ok']);
        $set = $call('import_settings_update', ['version' => 0, 'microsoft_365' => $app]);
        self::assertFalse($set['isError'] ?? false, json_encode($set, JSON_THROW_ON_ERROR));
        self::assertSame($app, $call('import_settings_get', [])['structuredContent']['microsoft_365']);
    }

    /** @param array<string, mixed>|null $app */
    private function put(string $path, string $secret, int $version, ?array $app): Response
    {
        return $this->http('PATCH', $path, $secret, ['microsoft_365' => $app], ['If-Match' => "\"v$version\""]);
    }

    private function importKey(Tenant $tenant): string
    {
        return $this->key($tenant, [Scope::MAILBOX_IMPORTS_READ, Scope::MAILBOX_IMPORTS_WRITE], 'Import key')['secret'];
    }

    private function mailbox(Tenant $tenant, string $address, ?string $newDomain = null): string
    {
        if ($newDomain !== null) {
            $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => $newDomain]);
        }
        return $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => $address, 'password' => 'mailkern-first-password'])->publicId;
    }

    /** @return array{0: int, 1: ?string} */
    private function answer(Response $response): array
    {
        return [$response->status, $response->data()['code'] ?? null];
    }
}
