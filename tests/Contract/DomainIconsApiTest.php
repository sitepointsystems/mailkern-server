<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Logger;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\DomainIcons\DomainIconService;
use Mailkern\MailServer\InternalApi;
use Mailkern\Tenancy\Role;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeLogoDev;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The domain icons from logo.dev, slice S1 (#1425): a tenant's switch, its own logo.dev secret key and the monthly
 * credit cap, over HTTP, MCP and the page, and the key for mk-mail over the internal API.
 *
 * - On by default (#2227) but nothing runs without a key, owners only (domain_icons:read and :write), another tenant 404.
 * - A publishable key (pk_) is refused; a secret key is checked with logo.dev's GET /v2/account (a fake: no real call in
 *   any test) and kept only when logo.dev takes it.
 * - The key is sealed, and never in an answer, the page, the MCP tool, the audit or a log line: a random canary key is
 *   searched for in each. It is opened only by mk-mail's internal call, and only while the setting is active.
 * - Removing it deletes the sealed value.
 */
final class DomainIconsApiTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';

    private FakeLogoDev $logoDev;
    /** @var resource */
    private $log;
    private string $canary;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $log = fopen('php://memory', 'w+b');
        self::assertIsResource($log);
        $this->log = $log;
        $this->services->useLogger(new Logger('debug', $this->log));
        $this->canary = 'sk_' . bin2hex(random_bytes(16));
        $this->logoDev = new FakeLogoDev();
        $this->logoDev->accounts[$this->canary] = ['plan' => 'community', 'remaining' => 500, 'allowance' => 500, 'renews_at' => '2027-01-01T00:00:00Z'];
        $this->services->useLogoDevAccount($this->logoDev);
    }

    public function testOnByDefaultWithoutAKeyAndForOwnersOnly(): void
    {
        foreach ([Scope::DOMAIN_ICONS_READ, Scope::DOMAIN_ICONS_WRITE] as $scope) {
            self::assertContains($scope, Scope::ALL);
            self::assertContains($scope, Role::scopes(Role::OWNER));
            self::assertNotContains($scope, Role::scopes(Role::MEMBER));
            self::assertNotContains($scope, Role::scopes(Role::VIEWER));
            self::assertNotContains($scope, Scope::DEFAULT);
        }
        $tenant = $this->tenant('Mail Co');
        $path = "/v1/tenants/{$tenant->publicId}/domain-icons";
        $none = $this->http('GET', $path, $this->iconKey($tenant));
        self::assertSame(200, $none->status, $none->body);
        $this->assertMatchesResponseSchema('domain_icons.get', 200, $none->data());
        self::assertSame([true, false, false, 400, null, 0, '"v0"'], [
            $none->data()['enabled'], $none->data()['active'], $none->data()['key']['set'], $none->data()['monthly_credit_cap'],
            $none->data()['account'], $none->data()['version'], $none->headers['ETag'] ?? null,
        ]);

        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($tenant, $role, "$role@example.com"));
            self::assertSame([403, 'missing_scope'], $this->answer($this->httpAs($session, 'GET', $path)), $role);
            self::assertSame([403, 'missing_scope'], $this->answer($this->httpAs($session, 'PATCH', $path, ['enabled' => true, 'key' => $this->canary], ['If-Match' => '"v0"'])), $role);
            self::assertSame([403, 'missing_scope'], $this->answer($this->httpAs($session, 'DELETE', "$path/key")), $role);
            self::assertSame(403, $this->browser($session, 'GET', "/tenants/{$tenant->publicId}/domain-icons")->status, $role);
        }
        $readOnly = $this->key($tenant, [Scope::DOMAIN_ICONS_READ], 'Reader')['secret'];
        self::assertSame(200, $this->http('GET', $path, $readOnly)->status);
        self::assertSame([403, 'missing_scope'], $this->answer($this->http('PATCH', $path, $readOnly, ['enabled' => true], ['If-Match' => '"v0"'])));

        // another tenant's owner and its keys: as if the tenant did not exist
        $other = $this->tenant('Other');
        $theirs = $this->key($other)['secret'];
        self::assertSame(404, $this->http('GET', $path, $theirs)->status);
        self::assertSame(404, $this->http('PATCH', $path, $theirs, ['enabled' => true, 'key' => $this->canary], ['If-Match' => '"v0"'])->status);
        self::assertSame(404, $this->http('DELETE', "$path/key", $theirs)->status);
        $stranger = $this->signIn($this->member($other, 'owner', 'stranger@example.com'));
        self::assertSame(404, $this->browser($stranger, 'GET', "/tenants/{$tenant->publicId}/domain-icons")->status);

        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenant_domain_icons'));
        self::assertSame([], $this->logoDev->asked, 'nothing refused reaches logo.dev');
    }

    public function testTheKeyIsCheckedSealedAndNeverShown(): void
    {
        $tenant = $this->tenant('Mail Co');
        $owner = $this->key($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/domain-icons";
        $bodies = [];

        $set = $this->http('PATCH', $path, $owner['secret'], ['enabled' => true, 'key' => " {$this->canary} "], ['If-Match' => '"v0"']);
        self::assertSame(200, $set->status, $set->body);
        $this->assertMatchesResponseSchema('domain_icons.update', 200, $set->data());
        $bodies[] = $set->body;
        self::assertSame([$this->canary], $this->logoDev->asked, 'logo.dev, and only logo.dev, saw the key, trimmed');
        $data = $set->data();
        self::assertSame([true, true, true, 1], [$data['enabled'], $data['active'], $data['key']['set'], $data['version']]);
        self::assertSame(['plan' => 'community', 'credits_remaining' => 500, 'monthly_allowance' => 500, 'renews_at' => '2027-01-01T00:00:00.000Z', 'checked_at' => '2026-12-03T12:00:00.000Z'], $data['account']);
        self::assertSame('2026-12-03T12:00:00.000Z', $data['key']['set_at']);

        $bodies[] = $this->http('GET', $path, $owner['secret'])->body;
        $bodies[] = $this->call($owner['actor'], 'domain_icons.get', ['tenant' => $tenant->publicId])->toResponse()->body;
        $tool = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'domain_icons_get', 'arguments' => ['tenant' => $tenant->publicId]]], $owner['actor']);
        self::assertTrue($tool['result']['structuredContent']['key']['set']);
        $bodies[] = json_encode($tool, JSON_THROW_ON_ERROR);
        // a refusal of the next key does not quote it either
        $wrong = 'sk_' . bin2hex(random_bytes(12));
        $refused = $this->http('PATCH', $path, $owner['secret'], ['key' => $wrong], ['If-Match' => '"v1"']);
        self::assertSame([422, ['/key']], [$refused->status, array_column($refused->data()['errors'] ?? [], 'pointer')]);
        $bodies[] = $refused->body;
        $session = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $page = $this->browser($session, 'GET', "/tenants/{$tenant->publicId}/domain-icons");
        self::assertSame(200, $page->status, $page->body);
        self::assertStringContainsString('A key is set', $page->body);
        $bodies[] = $page->body;
        $bodies[] = $this->browser($session, 'POST', "/tenants/{$tenant->publicId}/domain-icons", ['enabled' => '1', 'monthly_credit_cap' => 'lots', 'key' => $this->canary, '_version' => '1'])->body;
        $bodies[] = $this->http('GET', '/v1/audit-events', $owner['secret'], query: ['limit' => 100])->body;

        // mk-mail's internal call is where it is opened, and the log names the tenant only
        $internal = $this->keyCall($tenant->publicId);
        self::assertSame([200, ['key' => $this->canary], 'no-store'], [$internal->status, $internal->data(), $internal->headers['Cache-Control'] ?? null]);
        $this->assertInternalSchema($internal);

        $stored = (string) $this->db->value('SELECT key_sealed FROM tenant_domain_icons WHERE tenant_id = ?', [$tenant->id]);
        self::assertStringStartsWith('v1.', $stored);
        self::assertSame($this->canary, $this->services->encryptor()->decrypt($stored, DomainIconService::context($tenant->publicId)));
        $audit = implode("\n", array_map(static fn (array $r): string => json_encode($r, JSON_THROW_ON_ERROR), $this->db->rows('SELECT * FROM audit_events')));
        rewind($this->log);
        $logged = (string) stream_get_contents($this->log);
        self::assertStringContainsString('domain icon key read', $logged);
        foreach ([$this->canary, $wrong] as $secret) {
            foreach ($bodies as $i => $body) {
                self::assertStringNotContainsString($secret, $body, "answer $i");
            }
            self::assertStringNotContainsString($secret, $audit);
            self::assertStringNotContainsString($secret, $logged);
            self::assertStringNotContainsString($secret, $stored);
        }
    }

    public function testAPublishableKeyAWrongKeyAndAnUnreachableLogoDevAreRefusedAndNothingIsKept(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->iconKey($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/domain-icons";
        $patch = fn (array $body): Response => $this->http('PATCH', $path, $secret, $body, ['If-Match' => '"v0"']);

        $publishable = $patch(['key' => 'pk_' . bin2hex(random_bytes(10))]);
        self::assertSame([422, 'publishable_key'], [$publishable->status, $publishable->data()['errors'][0]['code'] ?? null], $publishable->body);
        self::assertStringContainsString('secret key (sk_)', $publishable->data()['errors'][0]['message']);
        $this->assertMatchesResponseSchema('domain_icons.update', 422, $publishable->data());
        foreach (['', '   ', 'not a key', 'sk_short', 'sk_' . str_repeat('a', 201), "sk_abcdefgh\nsk_abcdefgh"] as $nonsense) {
            self::assertSame([422, ['/key']], [$patch(['key' => $nonsense])->status, array_column($patch(['key' => $nonsense])->data()['errors'] ?? [], 'pointer')], json_encode($nonsense));
        }
        self::assertSame([422, ['/monthly_credit_cap']], [$patch(['monthly_credit_cap' => 1])->status, array_column($patch(['monthly_credit_cap' => 1])->data()['errors'] ?? [], 'pointer')]);
        self::assertSame(422, $patch(['monthly_credit_cap' => DomainIconService::MAX_CAP + 1])->status);
        self::assertSame(422, $patch(['enabled' => 'yes'])->status);
        self::assertSame(422, $patch(['enabled' => true, 'secret' => 'x'])->status, 'no other field is taken');
        self::assertSame([], $this->logoDev->asked, 'a key that is not a secret key is never sent to logo.dev');

        $unknown = 'sk_' . bin2hex(random_bytes(12));
        $refused = $patch(['enabled' => true, 'key' => $unknown]);
        self::assertSame([422, 'key_refused'], [$refused->status, $refused->data()['errors'][0]['code'] ?? null], $refused->body);
        $this->logoDev->suspended[] = $this->canary;
        self::assertSame([422, 'key_refused'], [$patch(['key' => $this->canary])->status, $patch(['key' => $this->canary])->data()['errors'][0]['code'] ?? null]);
        $this->logoDev->suspended = [];
        $this->logoDev->down = true;
        self::assertSame([503, 'logo_dev_unavailable'], $this->answer($patch(['enabled' => true, 'key' => $this->canary])));
        $this->logoDev->down = false;
        foreach ([500, 429, 200] as $status) {
            $this->logoDev->status = $status;
            self::assertSame([503, 'logo_dev_unavailable'], $this->answer($patch(['key' => $this->canary])), "logo.dev answered $status");
        }
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenant_domain_icons'), 'nothing is kept, not even the switch');
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action LIKE 'domain_icons.%'"));
    }

    public function testTheChecksOfKeysAreCountedPerTenantAndHour(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->iconKey($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/domain-icons";
        for ($i = 0; $i < DomainIconService::KEY_CHECKS_PER_HOUR; $i++) {
            self::assertSame(422, $this->http('PATCH', $path, $secret, ['key' => 'sk_' . bin2hex(random_bytes(12))], ['If-Match' => '"v0"'])->status);
        }
        $limited = $this->http('PATCH', $path, $secret, ['key' => $this->canary], ['If-Match' => '"v0"']);
        self::assertSame([429, 'key_check_limit'], $this->answer($limited));
        self::assertCount(DomainIconService::KEY_CHECKS_PER_HOUR, $this->logoDev->asked);
        // the switch and the cap need no check
        self::assertSame(200, $this->http('PATCH', $path, $secret, ['enabled' => true], ['If-Match' => '"v0"'])->status);
    }

    public function testTheSwitchTheCapAndTheKeyByVersionEachAudited(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->iconKey($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/domain-icons";
        $patch = fn (int $version, array $body): Response => $this->http('PATCH', $path, $secret, $body, ['If-Match' => "\"v$version\""]);

        self::assertSame([428, 'version_required'], $this->answer($this->http('PATCH', $path, $secret, ['enabled' => true])));
        $on = $patch(0, ['enabled' => true]);
        self::assertSame([true, false, false, 400, 0], [$on->data()['enabled'], $on->data()['active'], $on->data()['key']['set'], $on->data()['monthly_credit_cap'], $on->data()['version']], 'on without a key: nothing runs');
        self::assertSame(0, $patch(0, ['enabled' => true, 'monthly_credit_cap' => 400])->data()['version'], 'the same again changes nothing');
        self::assertSame(412, $patch(1, ['enabled' => false])->status);
        $capped = $patch(0, ['monthly_credit_cap' => null]);
        self::assertSame([null, 1], [$capped->data()['monthly_credit_cap'], $capped->data()['version']]);
        $keyed = $patch(1, ['key' => $this->canary, 'monthly_credit_cap' => 100]);
        self::assertSame([true, true, 100, 2], [$keyed->data()['active'], $keyed->data()['key']['set'], $keyed->data()['monthly_credit_cap'], $keyed->data()['version']]);
        $second = 'sk_' . bin2hex(random_bytes(16));
        $this->logoDev->accounts[$second] = ['plan' => 'pro', 'remaining' => 15000, 'allowance' => 15000, 'renews_at' => '2027-01-01T00:00:00Z'];
        $this->db->execute("UPDATE tenant_domain_icons SET key_refused_at = '2026-12-02 09:00:00', paused_until = '2027-01-01 00:00:00', paused_reason = 'credits' WHERE tenant_id = ?", [$tenant->id]);
        self::assertFalse($this->http('GET', $path, $secret)->data()['active'], 'a refused key does not run');
        $replaced = $patch(2, ['key' => $second]);
        self::assertSame([true, null, null, 'pro', 3], [$replaced->data()['active'], $replaced->data()['key']['refused_at'], $replaced->data()['status']['paused_until'], $replaced->data()['account']['plan'], $replaced->data()['version']], 'a new key clears the refusal and the pause of the old one');
        $off = $patch(3, ['enabled' => false]);
        self::assertSame([false, false, true], [$off->data()['enabled'], $off->data()['active'], $off->data()['key']['set']], 'off keeps the key');

        $audit = array_map(static fn (array $row): array => [$row['action'], json_decode((string) $row['detail'], true)], $this->db->rows("SELECT action, detail FROM audit_events WHERE tenant_id = ? AND action LIKE 'domain_icons.%' ORDER BY id", [$tenant->id]));
        self::assertSame([
            ['domain_icons.cap_changed', ['before' => 400, 'after' => null]],
            ['domain_icons.cap_changed', ['before' => null, 'after' => 100]],
            ['domain_icons.key_set', ['plan' => 'community']],
            ['domain_icons.key_replaced', ['plan' => 'pro']],
            ['domain_icons.disabled', ['key_set' => true]],
        ], $audit);
    }

    public function testRemovingTheKeyDeletesTheSealedValue(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->iconKey($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/domain-icons";
        self::assertSame(200, $this->http('DELETE', "$path/key", $secret)->status, 'no key is not an error');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenant_domain_icons'));
        self::assertSame(200, $this->http('PATCH', $path, $secret, ['enabled' => true, 'key' => $this->canary], ['If-Match' => '"v0"'])->status);
        self::assertSame(200, $this->keyCall($tenant->publicId)->status);

        $removed = $this->http('DELETE', "$path/key", $secret);
        self::assertSame(200, $removed->status, $removed->body);
        $this->assertMatchesResponseSchema('domain_icons.key_delete', 200, $removed->data());
        self::assertSame([true, false, false, null, 2], [$removed->data()['enabled'], $removed->data()['active'], $removed->data()['key']['set'], $removed->data()['account'], $removed->data()['version']]);
        self::assertSame([null, null, null], array_values($this->db->row('SELECT key_sealed, key_set_at, account_checked_at FROM tenant_domain_icons WHERE tenant_id = ?', [$tenant->id]) ?? []));
        self::assertSame([404, 'no_key'], $this->answer($this->keyCall($tenant->publicId)));
        self::assertSame(2, $this->http('DELETE', "$path/key", $secret)->data()['version'], 'twice changes nothing');
        self::assertSame(['domain_icons.key_set', 'domain_icons.key_removed'], $this->db->column("SELECT action FROM audit_events WHERE action LIKE 'domain_icons.%' ORDER BY id"));
    }

    /** A first save keeps the cap it gives, and null in place of the default; only a first save without one gets 400. */
    public function testAFirstSaveKeepsTheCapItGives(): void
    {
        foreach ([[['monthly_credit_cap' => 200], 200], [['monthly_credit_cap' => null], null], [['enabled' => false], 400]] as [$body, $cap]) {
            $tenant = $this->tenant('Mail Co ' . bin2hex(random_bytes(3)));
            $saved = $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/domain-icons", $this->iconKey($tenant), $body, ['If-Match' => '"v0"']);
            self::assertSame(200, $saved->status, $saved->body);
            self::assertArrayHasKey('monthly_credit_cap', $saved->data());
            self::assertSame($cap, $saved->data()['monthly_credit_cap'], json_encode($body) . $saved->body);
        }
    }

    public function testMkMailGetsTheKeyOnlyWhileTheSettingIsActive(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->iconKey($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/domain-icons";
        self::assertSame([404, 'no_key'], $this->answer($this->keyCall($tenant->publicId)), 'nothing set');
        self::assertSame(200, $this->http('PATCH', $path, $secret, ['enabled' => false, 'key' => $this->canary], ['If-Match' => '"v0"'])->status);
        self::assertSame([404, 'no_key'], $this->answer($this->keyCall($tenant->publicId)), 'a key, but off');
        self::assertSame(200, $this->http('PATCH', $path, $secret, ['enabled' => true], ['If-Match' => '"v1"'])->status);
        self::assertSame(200, $this->keyCall($tenant->publicId)->status);
        self::assertSame(401, $this->keyCall($tenant->publicId, 'not-the-service-token-0123456789abcdef')->status);
        self::assertSame(404, $this->keyCall($tenant->publicId, port: 8080)->status, 'not on the public port');
        self::assertSame([404, 'no_key'], $this->answer($this->keyCall('tnt_00000000000000000000000000')));

        $this->db->execute("UPDATE tenant_domain_icons SET key_refused_at = '2026-12-03 11:00:00' WHERE tenant_id = ?", [$tenant->id]);
        self::assertSame(404, $this->keyCall($tenant->publicId)->status, 'logo.dev refused it');
        $this->db->execute('UPDATE tenant_domain_icons SET key_refused_at = NULL WHERE tenant_id = ?', [$tenant->id]);
        $this->db->execute("UPDATE tenants SET status = 'suspended' WHERE id = ?", [$tenant->id]);
        self::assertSame(404, $this->keyCall($tenant->publicId)->status, 'a suspended tenant');
        $this->db->execute("UPDATE tenants SET status = 'active' WHERE id = ?", [$tenant->id]);

        // the sealed key copied onto another tenant's row does not open there
        $other = $this->tenant('Other');
        $this->db->execute('INSERT INTO tenant_domain_icons (tenant_id, enabled, key_sealed, key_set_at, key_set_by_label, version, updated_at, updated_by_label)'
            . " SELECT ?, 1, key_sealed, key_set_at, key_set_by_label, 1, updated_at, updated_by_label FROM tenant_domain_icons WHERE tenant_id = ?", [$other->id, $tenant->id]);
        self::assertSame([404, 'no_key'], $this->answer($this->keyCall($other->publicId)));
        rewind($this->log);
        self::assertStringContainsString('domain icon key does not open', (string) stream_get_contents($this->log));
        self::assertSame(200, $this->keyCall($tenant->publicId)->status);
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action LIKE '%key_read%'"), 'never audited');
    }

    /** A read of the key past 12 in an hour is a warning, naming the tenant only. */
    public function testManyReadsOfTheKeyInAnHourAreAWarning(): void
    {
        $tenant = $this->tenant('Mail Co');
        self::assertSame(200, $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/domain-icons", $this->iconKey($tenant), ['enabled' => true, 'key' => $this->canary], ['If-Match' => '"v0"'])->status);
        for ($i = 0; $i <= DomainIconService::READS_PER_HOUR; $i++) {
            self::assertSame(200, $this->keyCall($tenant->publicId)->status);
        }
        rewind($this->log);
        $lines = array_values(array_filter(array_map(static fn (string $l): mixed => json_decode($l, true), explode("\n", (string) stream_get_contents($this->log)))));
        $warnings = array_values(array_filter($lines, static fn (array $l): bool => $l['message'] === 'domain icon key read more often than the lookups need'));
        self::assertCount(1, $warnings);
        self::assertSame(['tenant' => $tenant->publicId, 'reads_this_hour' => 13, 'limit' => 12], array_diff_key($warnings[0], ['time' => 1, 'level' => 1, 'message' => 1]));
        $reads = array_values(array_filter($lines, static fn (array $l): bool => $l['message'] === 'domain icon key read'));
        self::assertSame(['tenant' => $tenant->publicId], array_diff_key($reads[0], ['time' => 1, 'level' => 1, 'message' => 1]));
    }

    /**
     * The key is opened in one place: DomainIconService::keyForMailServer, which only the internal call uses. No other
     * code reads the sealed column or decrypts with the key's context.
     */
    public function testTheKeyIsOpenedOnlyForTheInternalCall(): void
    {
        $root = dirname(__DIR__, 2);
        $readers = [];
        $files = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator("$root/src", \FilesystemIterator::SKIP_DOTS));
        foreach ($files as $file) {
            $code = (string) file_get_contents($file->getPathname());
            if (str_contains($code, 'tenant_domain_icons') && str_contains($code, 'key_sealed') || str_contains($code, 'keyForMailServer(')) {
                $readers[] = str_replace('\\', '/', substr($file->getPathname(), strlen($root) + 1));
            }
        }
        sort($readers);
        self::assertSame(['src/MailServer/DomainIcons/DomainIconService.php', 'src/MailServer/DomainIcons/DomainIconSettings.php', 'src/MailServer/DomainIcons/DomainIconSource.php', 'src/MailServer/InternalApi.php'], $readers);
        // the setting looks at the sealed column only for whether a key is there
        $settings = (string) file_get_contents("$root/src/MailServer/DomainIcons/DomainIconSettings.php");
        self::assertStringNotContainsString('decrypt', $settings);
        self::assertStringNotContainsString('Encryptor', $settings);
        $service = (string) file_get_contents("$root/src/MailServer/DomainIcons/DomainIconService.php");
        self::assertSame(0, substr_count($service, '->decrypt('));
        // a tenant's key in keyForMailServer, the operator key (#1498) in operatorKeyForMailServer, and nowhere else
        self::assertSame(2, substr_count($service, '->open('), 'through the shared TenantSecret (#1465)');
        self::assertSame(1, preg_match('/function keyForMailServer\(.*?\n    }\n/s', $service, $method));
        self::assertSame(1, substr_count($method[0], '->open('));
        self::assertSame(1, preg_match('/function operatorKeyForMailServer\(.*?\n    }\n/s', $service, $operator));
        self::assertSame(1, substr_count($operator[0], '->open('));
        $internal = (string) file_get_contents("$root/src/MailServer/InternalApi.php");
        self::assertSame(1, preg_match_all('/(?<![A-Za-z])keyForMailServer\(/', $internal));
        self::assertSame(1, substr_count($internal, 'operatorKeyForMailServer('));
    }

    public function testADeletedTenantCannotTurnItOnButCanRemoveItsKey(): void
    {
        $tenant = $this->tenant('Mail Co');
        $session = $this->operatorSession();
        $path = "/v1/tenants/{$tenant->publicId}/domain-icons";
        self::assertSame(200, $this->httpAs($session, 'PATCH', $path, ['key' => $this->canary], ['If-Match' => '"v0"'])->status);
        $this->services->tenantService()->delete($this->operatorActor(), $tenant->publicId);
        self::assertSame([409, 'parent_deleted'], $this->answer($this->httpAs($session, 'PATCH', $path, ['enabled' => true], ['If-Match' => '"v1"'])));
        self::assertSame(200, $this->httpAs($session, 'DELETE', "$path/key")->status);
        self::assertNull($this->db->value('SELECT key_sealed FROM tenant_domain_icons WHERE tenant_id = ?', [$tenant->id]));
    }

    private function iconKey(Tenant $tenant): string
    {
        return $this->key($tenant, [Scope::DOMAIN_ICONS_READ, Scope::DOMAIN_ICONS_WRITE], 'Icon key')['secret'];
    }

    private function keyCall(string $tenant, string $token = self::TOKEN, int $port = InternalApi::DEFAULT_PORT): Response
    {
        $headers = ['authorization' => 'Bearer ' . $token, 'content-type' => 'application/json'];
        return $this->services->httpKernel()->handle(new Request('POST', "/internal/v1/domain-icons/$tenant/key", 'int-' . bin2hex(random_bytes(4)), $headers, [], '', [], [], '172.18.0.5', $port));
    }

    private function assertInternalSchema(Response $r): void
    {
        $spec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
        $errors = (new SchemaValidator())->errors(json_decode($r->body, false, 16, JSON_THROW_ON_ERROR), $spec->operation('internalDomainIconKey')->responses['200'] ?? []);
        self::assertSame([], $errors, 'the answer matches openapi/internal.yaml');
    }

    /** @return array{0: int, 1: ?string} */
    private function answer(Response $response): array
    {
        return [$response->status, $response->data()['code'] ?? null];
    }
}
