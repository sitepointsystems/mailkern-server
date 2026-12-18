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
use Mailkern\MailServer\InternalApi;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeLogoDev;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The domain icons, slice S2's control plane part (#1480), with the owner's CDN test mode:
 * - the source per tenant, api (the default) or cdn_test, where the key is a publishable key (pk_) checked with one
 *   fetch from the CDN (a fake: no call to logo.dev in any test), and a secret key is refused; in api a pk_ is refused;
 * - the request cap of the test mode;
 * - mk-mail's list of the tenants to run for, and the status a run writes back.
 * The publishable key is a random canary searched for in every answer, the audit and the log.
 */
final class DomainIconsSourceAndRunsTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';

    private FakeLogoDev $logoDev;
    /** @var resource */
    private $log;
    private string $secretKey;
    private string $publishable;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $log = fopen('php://memory', 'w+b');
        self::assertIsResource($log);
        $this->log = $log;
        $this->services->useLogger(new Logger('debug', $this->log));
        $this->secretKey = 'sk_' . bin2hex(random_bytes(16));
        $this->publishable = 'pk_' . bin2hex(random_bytes(16));
        $this->logoDev = new FakeLogoDev();
        $this->logoDev->accounts[$this->secretKey] = ['plan' => 'community', 'remaining' => 500, 'allowance' => 500, 'renews_at' => '2027-01-01T00:00:00Z'];
        $this->logoDev->publishable[] = $this->publishable;
        $this->services->useLogoDevAccount($this->logoDev);
    }

    public function testTheCdnTestModeTakesAPublishableKeyOnly(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->iconKey($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/domain-icons";
        $bodies = [];

        $none = $this->http('GET', $path, $secret);
        self::assertSame(['api', 5000, 0], [$none->data()['source'], $none->data()['monthly_request_cap'], $none->data()['status']['requests_this_month']]);

        $sk = $this->http('PATCH', $path, $secret, ['source' => 'cdn_test', 'enabled' => true, 'key' => $this->secretKey], ['If-Match' => '"v0"']);
        self::assertSame([422, ['/key'], ['secret_key']], [$sk->status, array_column($sk->data()['errors'] ?? [], 'pointer'), array_column($sk->data()['errors'] ?? [], 'code')]);
        $pk = $this->http('PATCH', $path, $secret, ['enabled' => true, 'key' => $this->publishable], ['If-Match' => '"v0"']);
        self::assertSame([422, ['publishable_key']], [$pk->status, array_column($pk->data()['errors'] ?? [], 'code')]);
        $badSource = $this->http('PATCH', $path, $secret, ['source' => 'cdn'], ['If-Match' => '"v0"']);
        self::assertSame([422, ['/source']], [$badSource->status, array_column($badSource->data()['errors'] ?? [], 'pointer')]);
        self::assertSame([[], []], [$this->logoDev->asked, $this->logoDev->cdnAsked], 'nothing refused reaches logo.dev');
        $bodies[] = $pk->body;

        $set = $this->http('PATCH', $path, $secret, ['source' => 'cdn_test', 'enabled' => true, 'key' => " {$this->publishable} ", 'monthly_request_cap' => 300], ['If-Match' => '"v0"']);
        self::assertSame(200, $set->status, $set->body);
        $this->assertMatchesResponseSchema('domain_icons.update', 200, $set->data());
        $bodies[] = $set->body;
        $data = $set->data();
        self::assertSame(['cdn_test', true, true, 300, null], [$data['source'], $data['active'], $data['key']['set'], $data['monthly_request_cap'], $data['account']]);
        self::assertSame([[$this->publishable], []], [$this->logoDev->cdnAsked, $this->logoDev->asked], 'the CDN checked the publishable key; the account call was not made');
        self::assertNotSame($this->publishable, $this->db->value('SELECT key_sealed FROM tenant_domain_icons WHERE tenant_id = ?', [$tenant->id]));

        // back to the API needs a secret key in the same update
        $back = $this->http('PATCH', $path, $secret, ['source' => 'api'], ['If-Match' => '"v1"']);
        self::assertSame([422, ['key_required']], [$back->status, array_column($back->data()['errors'] ?? [], 'code')]);
        // a publishable key the CDN refuses, and a CDN that answers no JPEG
        $wrong = $this->http('PATCH', $path, $secret, ['key' => 'pk_' . bin2hex(random_bytes(12))], ['If-Match' => '"v1"']);
        self::assertSame([422, ['key_refused']], [$wrong->status, array_column($wrong->data()['errors'] ?? [], 'code')]);
        $this->logoDev->cdnType = 'text/html';
        $html = $this->http('PATCH', $path, $secret, ['key' => $this->publishable], ['If-Match' => '"v1"']);
        self::assertSame(503, $html->status);
        $this->logoDev->cdnType = 'image/jpeg';
        $api = $this->http('PATCH', $path, $secret, ['source' => 'api', 'key' => $this->secretKey], ['If-Match' => '"v1"']);
        self::assertSame(200, $api->status, $api->body);
        self::assertSame(['api', 'community'], [$api->data()['source'], $api->data()['account']['plan']]);

        $session = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $bodies[] = $this->browser($session, 'GET', "/tenants/{$tenant->publicId}/domain-icons")->body;
        $bodies[] = (string) json_encode($this->db->rows("SELECT * FROM audit_events WHERE action LIKE 'domain_icons.%'"));
        rewind($this->log);
        $bodies[] = (string) stream_get_contents($this->log);
        foreach ($bodies as $i => $body) {
            self::assertStringNotContainsString($this->publishable, $body, "body $i");
            self::assertStringNotContainsString(substr($this->publishable, 3, 12), $body, "a part of the key in body $i");
        }
        self::assertSame(['domain_icons.enabled', 'domain_icons.source_changed', 'domain_icons.request_cap_changed', 'domain_icons.key_set', 'domain_icons.source_changed', 'domain_icons.key_replaced'],
            $this->db->column("SELECT action FROM audit_events WHERE action LIKE 'domain_icons.%' ORDER BY id"));
    }

    public function testThePageWarnsOfTheTestMode(): void
    {
        $tenant = $this->tenant('Mail Co');
        $session = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $page = $this->browser($session, 'GET', "/tenants/{$tenant->publicId}/domain-icons");
        self::assertSame(200, $page->status, $page->body);
        self::assertStringContainsString("Test mode. logo.dev's fair use page does not allow a server to fetch CDN images. Use it only with your own account while testing.", html_entity_decode($page->body, ENT_QUOTES));
        self::assertStringContainsString('each domain is fetched once, and again only after 30 days', $page->body);
        self::assertStringContainsString('name="monthly_request_cap"', $page->body);
    }

    public function testMkMailListsTheTenantsToRunForWithoutAKey(): void
    {
        $api = $this->tenant('Api Co');
        $cdn = $this->tenant('Cdn Co');
        $off = $this->tenant('Off Co');
        foreach ([$api, $cdn, $off] as $i => $t) {
            $this->db->execute('UPDATE tenants SET mail_store_id = ? WHERE id = ?', [sprintf('%08d-0000-4000-8000-000000000000', $i + 1), $t->id]);
        }
        self::assertSame(200, $this->http('PATCH', "/v1/tenants/{$api->publicId}/domain-icons", $this->iconKey($api), ['enabled' => true, 'key' => $this->secretKey], ['If-Match' => '"v0"'])->status);
        self::assertSame(200, $this->http('PATCH', "/v1/tenants/{$cdn->publicId}/domain-icons", $this->iconKey($cdn), ['enabled' => true, 'source' => 'cdn_test', 'key' => $this->publishable], ['If-Match' => '"v0"'])->status);
        self::assertSame(200, $this->http('PATCH', "/v1/tenants/{$off->publicId}/domain-icons", $this->iconKey($off), ['key' => $this->secretKey], ['If-Match' => '"v0"'])->status);

        $list = $this->internal('GET', '/internal/v1/domain-icons/tenants');
        self::assertSame(200, $list->status, $list->body);
        self::assertSame('no-store', $list->headers['Cache-Control'] ?? null);
        $this->assertInternalSchema('internalDomainIconTenants', $list);
        self::assertStringNotContainsString($this->secretKey, $list->body);
        self::assertStringNotContainsString($this->publishable, $list->body);
        $tenants = $list->data()['tenants'];
        self::assertSame([$api->publicId, $cdn->publicId], array_column($tenants, 'tenant'));
        self::assertSame(['api', 400, 0, null], [$tenants[0]['source'], $tenants[0]['monthly_cap'], $tenants[0]['spent_this_month'], $tenants[0]['paused_until']]);
        self::assertSame(['cdn_test', 5000, '00000002-0000-4000-8000-000000000000'], [$tenants[1]['source'], $tenants[1]['monthly_cap'], $tenants[1]['tenant_store_id']]);
        self::assertIsList($tenants[0]['own_domains']);

        self::assertSame(401, $this->internal('GET', '/internal/v1/domain-icons/tenants', token: 'not-the-service-token-0123456789abcdef')->status);
        self::assertSame(404, $this->internal('GET', '/internal/v1/domain-icons/tenants', port: 8080)->status, 'not on the public port');
    }

    public function testARunWritesItsStatusBack(): void
    {
        $api = $this->tenant('Api Co');
        $cdn = $this->tenant('Cdn Co');
        foreach ([$api, $cdn] as $i => $t) {
            $this->db->execute('UPDATE tenants SET mail_store_id = ? WHERE id = ?', [sprintf('%08d-0000-4000-8000-000000000000', $i + 1), $t->id]);
        }
        $apiSecret = $this->iconKey($api);
        self::assertSame(200, $this->http('PATCH', "/v1/tenants/{$api->publicId}/domain-icons", $apiSecret, ['enabled' => true, 'key' => $this->secretKey], ['If-Match' => '"v0"'])->status);
        self::assertSame(200, $this->http('PATCH', "/v1/tenants/{$cdn->publicId}/domain-icons", $this->iconKey($cdn), ['enabled' => true, 'source' => 'cdn_test', 'key' => $this->publishable], ['If-Match' => '"v0"'])->status);

        $run = fn (Tenant $t, array $b): Response => $this->internal('POST', "/internal/v1/domain-icons/{$t->publicId}/status", $b + ['icons_found' => 2, 'domains_without_logo' => 3, 'spent' => 4, 'key_refused' => false, 'paused_until' => null, 'paused_reason' => null]);
        self::assertSame(204, $run($api, ['account' => ['credits_remaining' => 496, 'monthly_allowance' => 500, 'renews_at' => '2027-01-01T00:00:00Z']])->status);
        self::assertSame(204, $run($api, ['spent' => 2])->status);
        self::assertSame(204, $run($cdn, ['spent' => 3])->status);
        $a = $this->http('GET', "/v1/tenants/{$api->publicId}/domain-icons", $apiSecret)->data();
        self::assertSame([2, 3, 6, 0, '2026-12-03T12:00:00.000Z', 496, 1], [
            $a['status']['icons_found'], $a['status']['domains_without_logo'], $a['status']['credits_spent_this_month'], $a['status']['requests_this_month'],
            $a['status']['last_run_at'], $a['account']['credits_remaining'], $a['version'],
        ], 'counted, and the version did not move');
        $c = $this->http('GET', "/v1/tenants/{$cdn->publicId}/domain-icons", $this->iconKey($cdn))->data();
        self::assertSame([3, 0, null], [$c['status']['requests_this_month'], $c['status']['credits_spent_this_month'], $c['account']]);
        $listed = $this->internal('GET', '/internal/v1/domain-icons/tenants')->data()['tenants'];
        self::assertSame([6, 3], array_column($listed, 'spent_this_month'));

        // a pause is listed while it runs; a key logo.dev refused takes the tenant off the list
        self::assertSame(204, $run($api, ['spent' => 0, 'paused_until' => '2027-01-01T00:00:00Z', 'paused_reason' => 'cap'])->status);
        $listed = $this->internal('GET', '/internal/v1/domain-icons/tenants')->data()['tenants'];
        self::assertSame(['2027-01-01T00:00:00.000Z', 'cap'], [$listed[0]['paused_until'], $listed[0]['paused_reason']]);
        self::assertSame(204, $run($cdn, ['spent' => 0, 'key_refused' => true])->status);
        self::assertSame([$api->publicId], array_column($this->internal('GET', '/internal/v1/domain-icons/tenants')->data()['tenants'], 'tenant'));
        self::assertSame([404, 'no_key'], [$this->internal('POST', "/internal/v1/domain-icons/{$cdn->publicId}/key")->status, $this->internal('POST', "/internal/v1/domain-icons/{$cdn->publicId}/key")->data()['code'] ?? null]);
        rewind($this->log);
        self::assertStringContainsString('domain icon key refused by logo.dev', (string) stream_get_contents($this->log));

        self::assertSame(404, $run($this->tenant('Never set'), [])->status);
        self::assertSame(422, $this->internal('POST', "/internal/v1/domain-icons/{$api->publicId}/status", ['icons_found' => -1, 'domains_without_logo' => 0, 'spent' => 0, 'key_refused' => false, 'paused_until' => null, 'paused_reason' => null])->status);
        self::assertSame(422, $run($api, ['paused_reason' => 'tired'])->status);
    }

    private function iconKey(Tenant $tenant): string
    {
        return $this->key($tenant, [Scope::DOMAIN_ICONS_READ, Scope::DOMAIN_ICONS_WRITE], 'Icon key')['secret'];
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
