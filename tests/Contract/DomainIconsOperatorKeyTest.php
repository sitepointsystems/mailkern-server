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
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeLogoDev;
use Mailkern\Tests\Support\AppTestCase;

/**
 * One icon store per logo.dev account (#1498): the platform operator's logo.dev key.
 * - set, replaced and removed by platform operators only, on platform_domain_icons.* and the platform's page; the key
 *   is a random canary searched for in every answer, the page, the audit and the log, and sealed for the platform;
 * - every tenant without a key of its own that did not switch icons off is listed for mk-mail on it (account operator) with the
 *   operator key's caps, spend and pause; a tenant with its own key stays on its own; a tenant with the switch off,
 *   or whose own key logo.dev refused, is on neither;
 * - the operator key is opened only on its internal call, and its run's status is written to the operator row.
 * No call reaches logo.dev: the account check is a fake.
 */
final class DomainIconsOperatorKeyTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string PATH = '/v1/platform/domain-icons';

    private FakeLogoDev $logoDev;
    /** @var resource */
    private $log;
    private string $operatorKey;
    private string $tenantKey;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $log = fopen('php://memory', 'w+b');
        self::assertIsResource($log);
        $this->log = $log;
        $this->services->useLogger(new Logger('debug', $this->log));
        $this->operatorKey = 'sk_' . bin2hex(random_bytes(16));
        $this->tenantKey = 'sk_' . bin2hex(random_bytes(16));
        $this->logoDev = new FakeLogoDev();
        $this->logoDev->accounts[$this->operatorKey] = ['plan' => 'startup', 'remaining' => 1500, 'allowance' => 1500, 'renews_at' => '2027-01-01T00:00:00Z'];
        $this->logoDev->accounts[$this->tenantKey] = ['plan' => 'community', 'remaining' => 500, 'allowance' => 500, 'renews_at' => '2027-01-01T00:00:00Z'];
        $this->services->useLogoDevAccount($this->logoDev);
    }

    public function testOnlyOperatorsSetTheOperatorKeyAndItIsNeverShown(): void
    {
        $operator = $this->operatorActor();
        $bodies = [];

        $none = $this->call($operator, 'platform_domain_icons.get');
        self::assertSame(200, $none->status);
        $this->assertMatchesResponseSchema('platform_domain_icons.get', 200, $none->body);
        self::assertSame([false, false, false, 400, 5000, 0, 0], [
            $none->body['enabled'], $none->body['active'], $none->body['key']['set'], $none->body['monthly_credit_cap'], $none->body['monthly_request_cap'], $none->body['tenants_on_key'], $none->body['version'],
        ], 'off, no key, the default caps');

        // not a tenant's owner, not a tenant's API key, not a person without the operator flag
        $tenant = $this->tenant('Mail Co');
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $ownerKey = $this->key($tenant, Scope::ALL, 'All scopes')['secret'];
        foreach ([
            $this->call($owner, 'platform_domain_icons.get'),
            $this->call($owner, 'platform_domain_icons.update', [], [], ['enabled' => true, 'key' => $this->operatorKey], ['if-match' => '"v0"']),
            $this->call($owner, 'platform_domain_icons.key_delete'),
        ] as $refused) {
            self::assertSame([403, 'operator_required'], [$refused->status, $refused->body['code'] ?? null]);
        }
        self::assertSame(403, $this->http('PATCH', self::PATH, $ownerKey, ['enabled' => true, 'key' => $this->operatorKey], ['If-Match' => '"v0"'])->status);
        self::assertSame([], $this->logoDev->asked, 'nothing refused reaches logo.dev');

        $noVersion = $this->call($operator, 'platform_domain_icons.update', [], [], ['enabled' => true]);
        self::assertSame(428, $noVersion->status);
        $never = $this->call($operator, 'platform_domain_icons.update', [], [], ['never_look_up' => ['example.com']], ['if-match' => '"v0"']);
        self::assertSame([422, ['unknown_field']], [$never->status, array_column($never->body['errors'] ?? [], 'code')], 'the never look up lists are the tenants\' own');
        $pk = $this->call($operator, 'platform_domain_icons.update', [], [], ['key' => 'pk_' . bin2hex(random_bytes(12))], ['if-match' => '"v0"']);
        self::assertSame([422, ['publishable_key']], [$pk->status, array_column($pk->body['errors'] ?? [], 'code')]);

        $set = $this->call($operator, 'platform_domain_icons.update', [], [], ['enabled' => true, 'key' => " {$this->operatorKey} ", 'monthly_credit_cap' => 1000], ['if-match' => '"v0"']);
        self::assertSame(200, $set->status, (string) json_encode($set->body));
        $this->assertMatchesResponseSchema('platform_domain_icons.update', 200, $set->body);
        self::assertSame([true, true, true, 'startup', 1000, 1], [$set->body['enabled'], $set->body['active'], $set->body['key']['set'], $set->body['account']['plan'], $set->body['monthly_credit_cap'], $set->body['version']]);
        $bodies[] = (string) json_encode($set->body);
        self::assertSame([$this->operatorKey], $this->logoDev->asked, 'checked with logo.dev once');
        $sealed = (string) $this->db->value('SELECT key_sealed FROM platform_domain_icons WHERE id = 1');
        self::assertNotSame($this->operatorKey, $sealed);
        self::assertSame($this->operatorKey, $this->services->tenantSecret()->open(DomainIconService::AREA, DomainIconService::OPERATOR, DomainIconService::OPERATOR_PURPOSE, $sealed));
        try {
            $this->services->tenantSecret()->open(DomainIconService::AREA, DomainIconService::OPERATOR, DomainIconService::PURPOSE, $sealed);
            self::fail('the operator key opens as a tenant key');
        } catch (\Mailkern\Shared\Crypto\CryptoException) {
        }

        $stale = $this->call($operator, 'platform_domain_icons.update', [], [], ['enabled' => false], ['if-match' => '"v0"']);
        self::assertSame(412, $stale->status);

        // the page: operators only, the key never written back
        $session = $this->operatorSession();
        $page = $this->browser($session, 'GET', '/platform/domain-icons');
        self::assertSame(200, $page->status, $page->body);
        self::assertStringContainsString('A key is set', $page->body);
        self::assertStringContainsString('href="/platform/domain-icons"', $page->body, 'in the platform menu');
        $bodies[] = $page->body;
        $saved = $this->browser($session, 'POST', '/platform/domain-icons', ['_version' => '1', 'enabled' => '1', 'source' => 'api', 'monthly_credit_cap' => '800', 'monthly_request_cap' => '5000']);
        self::assertSame(303, $saved->status, $saved->body);
        self::assertSame([800, 2], [$this->call($operator, 'platform_domain_icons.get')->body['monthly_credit_cap'], $this->call($operator, 'platform_domain_icons.get')->body['version']], 'an empty key field keeps the key');
        $memberPage = $this->browser($this->signIn($this->member($tenant, 'owner', 'owner2@example.com')), 'GET', '/platform/domain-icons');
        self::assertNotSame(200, $memberPage->status, 'a tenant owner does not open it');
        self::assertStringNotContainsString('name="key"', $memberPage->body);

        $removed = $this->call($operator, 'platform_domain_icons.key_delete');
        self::assertSame([200, false, false, true], [$removed->status, $removed->body['key']['set'], $removed->body['active'], $removed->body['enabled']]);
        self::assertNull($this->db->value('SELECT key_sealed FROM platform_domain_icons WHERE id = 1'), 'remove deletes the sealed value');

        self::assertSame(
            ['platform_domain_icons.enabled', 'platform_domain_icons.cap_changed', 'platform_domain_icons.key_set', 'platform_domain_icons.cap_changed', 'platform_domain_icons.key_removed'],
            $this->db->column("SELECT action FROM audit_events WHERE action LIKE 'platform_domain_icons.%' ORDER BY id"),
        );
        self::assertSame([null], array_values(array_unique($this->db->column("SELECT tenant_id FROM audit_events WHERE action LIKE 'platform_domain_icons.%'"))), 'the platform\'s own log');
        $bodies[] = (string) json_encode($this->db->rows('SELECT * FROM audit_events'));
        rewind($this->log);
        $bodies[] = (string) stream_get_contents($this->log);
        foreach ($bodies as $i => $body) {
            self::assertStringNotContainsString($this->operatorKey, $body, "body $i");
            self::assertStringNotContainsString(substr($this->operatorKey, 3, 12), $body, "a part of the key in body $i");
        }
    }

    public function testTenantsWithoutAKeyOfTheirOwnRunOnTheOperatorKey(): void
    {
        $shared = $this->tenant('Shared Co');
        $own = $this->tenant('Own Co');
        $off = $this->tenant('Off Co');
        $refused = $this->tenant('Refused Co');
        foreach ([$shared, $own, $off, $refused] as $i => $t) {
            $this->db->execute('UPDATE tenants SET mail_store_id = ? WHERE id = ?', [sprintf('%08d-0000-4000-8000-000000000000', $i + 1), $t->id]);
        }
        self::assertSame(200, $this->patch($shared, ['enabled' => true])->status);
        self::assertSame(200, $this->patch($own, ['enabled' => true, 'key' => $this->tenantKey])->status);
        self::assertSame(200, $this->patch($off, ['enabled' => false, 'monthly_credit_cap' => 100])->status);
        self::assertSame(200, $this->patch($refused, ['enabled' => true, 'key' => $this->tenantKey])->status);
        self::assertSame(204, $this->internal('POST', "/internal/v1/domain-icons/{$refused->publicId}/status", $this->report(['key_refused' => true]))->status);

        // without an operator key, only the tenant with its own key runs
        self::assertSame([[$own->publicId], ['tenant']], $this->listed());
        self::assertSame([404, 'no_key'], [$this->internal('POST', '/internal/v1/domain-icons/operator-key')->status, $this->internal('POST', '/internal/v1/domain-icons/operator-key')->data()['code'] ?? null]);
        self::assertFalse($this->get($shared)['shared_account']);

        $operator = $this->operatorActor();
        self::assertSame(200, $this->call($operator, 'platform_domain_icons.update', [], [], ['enabled' => true, 'key' => $this->operatorKey, 'monthly_credit_cap' => 900], ['if-match' => '"v0"'])->status);
        self::assertSame(1, $this->call($operator, 'platform_domain_icons.get')->body['tenants_on_key']);

        $list = $this->internal('GET', '/internal/v1/domain-icons/tenants');
        $this->assertInternalSchema('internalDomainIconTenants', $list);
        self::assertStringNotContainsString($this->operatorKey, $list->body);
        self::assertSame([[$shared->publicId, $own->publicId], ['operator', 'tenant']], $this->listed(), 'the switch off and the refused own key are on neither');
        $tenants = $list->data()['tenants'];
        self::assertSame([900, 0], [$tenants[0]['monthly_cap'], $tenants[0]['spent_this_month']], 'the operator key\'s cap');
        self::assertSame(400, $tenants[1]['monthly_cap'], 'its own cap');
        $page = $this->browser($this->signIn($this->member($shared, 'owner', 'owner@example.com')), 'GET', "/tenants/{$shared->publicId}/domain-icons");
        self::assertStringContainsString('data-shared-account', $page->body);
        self::assertTrue($this->get($shared)['shared_account']);
        self::assertFalse($this->get($own)['shared_account']);

        // the operator key is opened only on its own call, and logged without it
        $key = $this->internal('POST', '/internal/v1/domain-icons/operator-key');
        self::assertSame([200, $this->operatorKey, 'no-store'], [$key->status, $key->data()['key'] ?? null, $key->headers['Cache-Control'] ?? null]);
        self::assertSame(401, $this->internal('POST', '/internal/v1/domain-icons/operator-key', token: 'not-the-service-token-0123456789abcdef')->status);
        self::assertSame(404, $this->internal('POST', '/internal/v1/domain-icons/operator-key', port: 8080)->status, 'not on the public port');
        self::assertSame([404, 'no_key'], [$this->internal('POST', "/internal/v1/domain-icons/{$shared->publicId}/key")->status, $this->internal('POST', "/internal/v1/domain-icons/{$shared->publicId}/key")->data()['code'] ?? null], 'a tenant on the operator key has no key of its own to hand over');

        // the run of the key writes to the operator key's status; a tenant on it gets its counts and nothing spent
        self::assertSame(204, $this->internal('POST', '/internal/v1/domain-icons/operator-status', $this->report(['spent' => 6, 'icons_found' => 3, 'account' => ['credits_remaining' => 1494, 'monthly_allowance' => 1500, 'renews_at' => '2027-01-01T00:00:00Z']]))->status);
        self::assertSame(204, $this->internal('POST', "/internal/v1/domain-icons/{$shared->publicId}/status", $this->report(['icons_found' => 2]))->status);
        $op = $this->call($operator, 'platform_domain_icons.get')->body;
        self::assertSame([6, 3, 1494, 1], [$op['status']['credits_spent_this_month'], $op['status']['icons_found'], $op['account']['credits_remaining'], $op['version']], 'counted, and the version did not move');
        self::assertSame([6, 0], array_column($this->internal('GET', '/internal/v1/domain-icons/tenants')->data()['tenants'], 'spent_this_month'));
        self::assertSame([2, 0], [$this->get($shared)['status']['icons_found'], $this->get($shared)['status']['credits_spent_this_month']]);

        // the shared cap's pause is the account's, listed on every tenant on it
        self::assertSame(204, $this->internal('POST', '/internal/v1/domain-icons/operator-status', $this->report(['paused_until' => '2027-01-01T00:00:00Z', 'paused_reason' => 'cap']))->status);
        self::assertSame('cap', $this->internal('GET', '/internal/v1/domain-icons/tenants')->data()['tenants'][0]['paused_reason']);

        // logo.dev refuses the operator key: no tenant is put on it until an operator replaces it
        self::assertSame(204, $this->internal('POST', '/internal/v1/domain-icons/operator-status', $this->report(['key_refused' => true]))->status);
        self::assertSame([[$own->publicId], ['tenant']], $this->listed());
        self::assertSame(404, $this->internal('POST', '/internal/v1/domain-icons/operator-key')->status);
        self::assertSame(422, $this->internal('POST', '/internal/v1/domain-icons/operator-status', $this->report(['paused_reason' => 'tired']))->status);

        // the tenant takes a key of its own: it runs on its own again
        self::assertSame(200, $this->call($operator, 'platform_domain_icons.update', [], [], ['key' => $this->operatorKey], ['if-match' => '"v1"'])->status, 'a run\'s status does not move the version');
        self::assertSame(200, $this->patch($shared, ['key' => $this->tenantKey], 0)->status);
        self::assertSame([[$shared->publicId, $own->publicId], ['tenant', 'tenant']], $this->listed());
        rewind($this->log);
        self::assertStringNotContainsString($this->operatorKey, (string) stream_get_contents($this->log));
    }

    /** @return array{0: list<string>, 1: list<string>} the tenants mk-mail is given, and the account of each */
    private function listed(): array
    {
        $tenants = $this->internal('GET', '/internal/v1/domain-icons/tenants')->data()['tenants'];
        return [array_column($tenants, 'tenant'), array_column($tenants, 'account')];
    }

    /** @param array<string, mixed> $body */
    private function patch(Tenant $tenant, array $body, int $version = 0): Response
    {
        return $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/domain-icons", $this->iconKey($tenant), $body, ['If-Match' => "\"v$version\""]);
    }

    /** @return array<string, mixed> */
    private function get(Tenant $tenant): array
    {
        return $this->http('GET', "/v1/tenants/{$tenant->publicId}/domain-icons", $this->iconKey($tenant))->data();
    }

    /**
     * @param array<string, mixed> $with
     * @return array<string, mixed>
     */
    private function report(array $with = []): array
    {
        return $with + ['icons_found' => 0, 'domains_without_logo' => 0, 'spent' => 0, 'key_refused' => false, 'paused_until' => null, 'paused_reason' => null];
    }

    private function iconKey(Tenant $tenant): string
    {
        return $this->key($tenant, [Scope::DOMAIN_ICONS_READ, Scope::DOMAIN_ICONS_WRITE], 'Icon key ' . bin2hex(random_bytes(3)))['secret'];
    }

    /** @param array<string, mixed>|null $body */
    private function internal(string $method, string $path, ?array $body = null, string $token = self::TOKEN, int $port = InternalApi::DEFAULT_PORT): Response
    {
        $headers = ['authorization' => 'Bearer ' . $token, 'content-type' => 'application/json'];
        $raw = $body === null ? '' : json_encode($body, JSON_THROW_ON_ERROR);
        return $this->services->httpKernel()->handle(new Request($method, $path, 'int-' . bin2hex(random_bytes(4)), $headers, [], $raw, [], [], '172.18.0.5', $port));
    }

    private function assertInternalSchema(string $operation, Response $r): void
    {
        $spec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
        $errors = (new SchemaValidator())->errors(json_decode($r->body, false, 16, JSON_THROW_ON_ERROR), $spec->operation($operation)->responses['200'] ?? []);
        self::assertSame([], $errors, 'the answer matches openapi/internal.yaml');
    }
}
