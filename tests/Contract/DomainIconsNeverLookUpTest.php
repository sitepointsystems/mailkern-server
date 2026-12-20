<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\DomainIcons\DomainIconService;
use Mailkern\MailServer\InternalApi;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeLogoDev;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The tenant's own "never look up" list of the domain icons (#1492): set through domain_icons.update and on the Domain
 * icons page (one domain a line, at most 500, plain host names only), kept in tenant_domain_icons.never_look_up,
 * audited by its counts, and handed to mk-mail with the tenant list, whichever the source. mk-mail's side (never
 * asking for them) is mailserver/internal/domainicons TestTheNeverLookUpListIsNeverSent.
 */
final class DomainIconsNeverLookUpTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';

    private FakeLogoDev $logoDev;
    private string $secretKey;
    private string $publishable;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $this->secretKey = 'sk_' . bin2hex(random_bytes(16));
        $this->publishable = 'pk_' . bin2hex(random_bytes(16));
        $this->logoDev = new FakeLogoDev();
        $this->logoDev->accounts[$this->secretKey] = ['plan' => 'community', 'remaining' => 500, 'allowance' => 500, 'renews_at' => '2027-01-01T00:00:00Z'];
        $this->logoDev->publishable[] = $this->publishable;
        $this->services->useLogoDevAccount($this->logoDev);
    }

    public function testTheListIsReadAsPlainHostNamesKeptAndAudited(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->iconKey($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/domain-icons";

        $none = $this->http('GET', $path, $secret);
        self::assertSame([], $none->data()['never_look_up'], 'no list until one is saved');

        $set = $this->http('PATCH', $path, $secret, ['never_look_up' => [' Partner.Example.COM. ', 'mail.supplier.example.org', 'partner.example.com', 'xn--bcher-kva.example']], ['If-Match' => '"v0"']);
        self::assertSame(200, $set->status, $set->body);
        $this->assertMatchesResponseSchema('domain_icons.update', 200, $set->data());
        self::assertSame(['partner.example.com', 'mail.supplier.example.org', 'xn--bcher-kva.example'], $set->data()['never_look_up'], 'lower case, without the final dot, once each, in the order given');
        self::assertSame("partner.example.com\nmail.supplier.example.org\nxn--bcher-kva.example", $this->db->value('SELECT never_look_up FROM tenant_domain_icons WHERE tenant_id = ?', [$tenant->id]));
        self::assertSame(1, $set->data()['version']);

        // the same list again changes nothing
        $same = $this->http('PATCH', $path, $secret, ['never_look_up' => ['partner.example.com', 'mail.supplier.example.org', 'xn--bcher-kva.example']], ['If-Match' => '"v1"']);
        self::assertSame([200, 1], [$same->status, $same->data()['version']]);

        // anything but a plain host name is refused, naming it, and nothing is kept
        foreach ([
            'https://example.com', 'example.com/path', 'example.com:443', 'someone@example.com', '*.example.com', 'exa mple.com',
            'localhost', '192.0.2.1', '[2001:db8::1]', '-bad.example.com', 'bad-.example.com', 'a..example.com',
            str_repeat('a', 64) . '.example.com', str_repeat('abcdefghi.', 26) . 'com', 'bücher.example',
        ] as $bad) {
            $r = $this->http('PATCH', $path, $secret, ['never_look_up' => ['fine.example.com', $bad]], ['If-Match' => '"v1"']);
            self::assertSame([422, ['/never_look_up'], ['host_name']], [$r->status, array_column($r->data()['errors'] ?? [], 'pointer'), array_column($r->data()['errors'] ?? [], 'code')], $bad);
        }
        $named = $this->http('PATCH', $path, $secret, ['never_look_up' => ['https://example.com', 'fine.example.com']], ['If-Match' => '"v1"']);
        self::assertStringContainsString('"https://example.com"', (string) ($named->data()['errors'][0]['message'] ?? ''));
        foreach (['example.com', ['example.com' => 'x'], [7]] as $wrong) {
            self::assertSame(422, $this->http('PATCH', $path, $secret, ['never_look_up' => $wrong], ['If-Match' => '"v1"'])->status);
        }

        // at most 500, counted once each
        $five = array_map(static fn (int $i): string => "d$i.example.com", range(1, 500));
        $full = $this->http('PATCH', $path, $secret, ['never_look_up' => [...$five, 'd1.example.com']], ['If-Match' => '"v1"']);
        self::assertSame([200, 500], [$full->status, count($full->data()['never_look_up'])]);
        $over = $this->http('PATCH', $path, $secret, ['never_look_up' => [...$five, 'd501.example.com']], ['If-Match' => '"v2"']);
        self::assertSame([422, ['too_many']], [$over->status, array_column($over->data()['errors'] ?? [], 'code')]);

        // an empty list is none
        $cleared = $this->http('PATCH', $path, $secret, ['never_look_up' => []], ['If-Match' => '"v2"']);
        self::assertSame([200, []], [$cleared->status, $cleared->data()['never_look_up']]);
        self::assertNull($this->db->value('SELECT never_look_up FROM tenant_domain_icons WHERE tenant_id = ?', [$tenant->id]));

        self::assertSame(
            [['before' => 0, 'after' => 3], ['before' => 3, 'after' => 500], ['before' => 500, 'after' => 0]],
            array_map(static fn (mixed $d): mixed => json_decode((string) $d, true), $this->db->column("SELECT detail FROM audit_events WHERE action = 'domain_icons.never_look_up_changed' ORDER BY id")),
        );
        self::assertSame([], $this->logoDev->asked, 'the list asks logo.dev nothing');
    }

    public function testAViewerCannotReadOrChangeIt(): void
    {
        $tenant = $this->tenant('Mail Co');
        $viewer = $this->key($tenant, [Scope::DOMAIN_ICONS_READ], 'Read only')['secret'];
        $r = $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/domain-icons", $viewer, ['never_look_up' => ['partner.example.com']], ['If-Match' => '"v0"']);
        self::assertSame(403, $r->status);
        self::assertSame(404, $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/domain-icons", $this->iconKey($this->tenant('Other Co')), ['never_look_up' => ['partner.example.com']], ['If-Match' => '"v0"'])->status, 'another tenant');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenant_domain_icons'));
    }

    public function testMkMailGetsTheListWithTheTenantInBothSources(): void
    {
        $api = $this->tenant('Api Co');
        $cdn = $this->tenant('Cdn Co');
        $bare = $this->tenant('Bare Co');
        foreach ([$api, $cdn, $bare] as $i => $t) {
            $this->db->execute('UPDATE tenants SET mail_store_id = ? WHERE id = ?', [sprintf('%08d-0000-4000-8000-000000000000', $i + 1), $t->id]);
        }
        self::assertSame(200, $this->http('PATCH', "/v1/tenants/{$api->publicId}/domain-icons", $this->iconKey($api), ['enabled' => true, 'key' => $this->secretKey, 'never_look_up' => ['partner.example.com', 'mail.supplier.example.org']], ['If-Match' => '"v0"'])->status);
        self::assertSame(200, $this->http('PATCH', "/v1/tenants/{$cdn->publicId}/domain-icons", $this->iconKey($cdn), ['enabled' => true, 'source' => 'cdn_test', 'key' => $this->publishable, 'never_look_up' => ['bank.example.net']], ['If-Match' => '"v0"'])->status);
        self::assertSame(200, $this->http('PATCH', "/v1/tenants/{$bare->publicId}/domain-icons", $this->iconKey($bare), ['enabled' => true, 'key' => $this->secretKey], ['If-Match' => '"v0"'])->status);

        $list = $this->internal('GET', '/internal/v1/domain-icons/tenants');
        self::assertSame(200, $list->status, $list->body);
        $spec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
        self::assertSame([], (new SchemaValidator())->errors(json_decode($list->body, false, 16, JSON_THROW_ON_ERROR), $spec->operation('internalDomainIconTenants')->responses['200'] ?? []));
        $tenants = array_column($list->data()['tenants'], null, 'tenant');
        self::assertSame(['partner.example.com', 'mail.supplier.example.org'], $tenants[$api->publicId]['never_look_up']);
        self::assertSame(['cdn_test', ['bank.example.net']], [$tenants[$cdn->publicId]['source'], $tenants[$cdn->publicId]['never_look_up']]);
        self::assertSame([], $tenants[$bare->publicId]['never_look_up']);
    }

    public function testTheHostNameCheckReadsAsMkMailDoes(): void
    {
        self::assertSame('example.com', DomainIconService::hostName('EXAMPLE.com.'));
        self::assertSame('a-b.example.co.uk', DomainIconService::hostName(' a-b.example.co.uk '));
        foreach (['', '.', 'com', 'example..com', '1.2.3.4', 'example.123', 'ex_ample.com', "example.com\n"] as $bad) {
            if ($bad === "example.com\n") {
                self::assertSame('example.com', DomainIconService::hostName($bad), 'a line end is trimmed');
                continue;
            }
            self::assertNull(DomainIconService::hostName($bad), $bad);
        }
    }

    public function testThePageKeepsTheListOneALine(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/domain-icons";

        $page = $this->browser($owner, 'GET', $at);
        self::assertSame(200, $page->status, $page->body);
        self::assertStringContainsString('name="never_look_up"', $page->body);
        self::assertStringContainsString('one a line, at most 500', $page->body);

        $refused = $this->browser($owner, 'POST', $at, ['monthly_credit_cap' => '400', 'never_look_up' => "partner.example.com\r\nhttps://bad.example.com/x\r\n", '_version' => '0']);
        self::assertSame(422, $refused->status, $refused->body);
        self::assertStringContainsString('Not a domain name: &quot;https://bad.example.com/x&quot;', $refused->body);
        self::assertStringContainsString("partner.example.com\r\nhttps://bad.example.com/x", $refused->body, 'the list as it was sent, to correct');

        $saved = $this->browser($owner, 'POST', $at, ['monthly_credit_cap' => '400', 'never_look_up' => "partner.example.com\r\n\r\n  Supplier.Example.ORG  \r\n", '_version' => '0']);
        self::assertSame(303, $saved->status, $saved->body);
        self::assertSame("partner.example.com\nsupplier.example.org", $this->db->value('SELECT never_look_up FROM tenant_domain_icons WHERE tenant_id = ?', [$tenant->id]));
        self::assertStringContainsString(">partner.example.com\nsupplier.example.org</textarea>", $this->browser($owner, 'GET', $at)->body);

        // emptied on the page: no list
        self::assertSame(303, $this->browser($owner, 'POST', $at, ['monthly_credit_cap' => '400', 'never_look_up' => '', '_version' => '1'])->status);
        self::assertNull($this->db->value('SELECT never_look_up FROM tenant_domain_icons WHERE tenant_id = ?', [$tenant->id]));
    }

    private function iconKey(Tenant $tenant): string
    {
        return $this->key($tenant, [Scope::DOMAIN_ICONS_READ, Scope::DOMAIN_ICONS_WRITE], 'Icon key')['secret'];
    }

    private function internal(string $method, string $path): Response
    {
        $headers = ['authorization' => 'Bearer ' . self::TOKEN, 'content-type' => 'application/json'];
        return $this->services->httpKernel()->handle(new Request($method, $path, 'int-' . bin2hex(random_bytes(4)), $headers, [], '', [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
    }
}
