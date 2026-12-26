<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Kernel\Services;
use Mailkern\MailServer\DomainConnect\DomainConnect;
use Mailkern\MailServer\DomainConnect\DomainConnectSigner;
use Mailkern\MailServer\DomainConnect\DomainConnectTemplate;
use Mailkern\MailServer\MailDomain;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeDnsResolver;
use Mailkern\Tests\Fakes\FakeDomainConnectHttp;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Connect your DNS (work item #602) over HTTP, MCP and the domain page, against a fake DNS provider and fake DNS: no
 * request leaves the process and no real zone changes. The signing key is made by the test and thrown away.
 */
final class DomainConnectApiTest extends AppTestCase
{
    private static ?string $pem = null;
    private FakeDnsResolver $dns;
    private FakeDomainConnectHttp $provider;

    protected function setUp(): void
    {
        parent::setUp();
        self::$pem ??= DomainConnectSigner::generate();
        $this->configure(['DOMAIN_CONNECT_PRIVATE_KEY' => self::$pem]);
    }

    /** @param array<string, string> $settings */
    private function configure(array $settings): void
    {
        $this->services = new Services($this->configWith($settings + [
            'MAILSERVER_MX_HOST' => 'mx.mailkern.example',
            'MAILSERVER_CLIENT_HOST' => 'mail.mailkern.example',
            'PUBLIC_URL' => 'https://app.mailkern.example',
            // the published template writes _pop3s._tcp; the domain page asks for it where POP3 is served (#708)
            'MK_MAIL_POP3S_ADDR' => ':995',
            'MK_MAIL_PUBLISH_POP3S' => '995',
        ]), $this->clock);
        $this->dns = new FakeDnsResolver();
        $this->provider = new FakeDomainConnectHttp();
        $this->services->useDnsResolver($this->dns);
        $this->services->useDomainConnectHttp($this->provider);
    }

    /** @return array{0: Tenant, 1: MailDomain, 2: string, 3: string} the tenant, the domain, an API key and the path */
    private function domain(string $name = 'example.com', bool $inbound = true): array
    {
        $tenant = $this->tenant("Mail Co $name");
        $domain = $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => $name, 'inbound_enabled' => $inbound]);
        return [$tenant, $domain, $this->key($tenant, Scope::ALL)['secret'], "/v1/tenants/{$tenant->publicId}/mail-domains/{$domain->publicId}/dns-connect"];
    }

    /** Publish what the domain's page asks for, except the purposes given. */
    private function publishAll(MailDomain $domain, array $except = []): void
    {
        foreach ($this->services->mailDomainService()->dkimRecords($domain) as $record) {
            if (!in_array('dkim', $except, true)) {
                $this->dns->publish((string) $record['name'], 'TXT', [(string) $record['value']]);
            }
        }
        foreach ($this->services->mailDomainService()->dnsRecords($domain) as $record) {
            $purpose = str_starts_with((string) $record['purpose'], 'srv_') ? 'srv' : (string) $record['purpose'];
            if (!in_array($purpose, $except, true)) {
                $this->dns->publish((string) $record['name'], (string) $record['type'], [rtrim((string) $record['value'], '.')]);
            }
        }
    }

    /** Every record but Mailkern's own DKIM ones, which no mail uses (#1863): the template has them, the button does not ask. */
    public function testTheTemplateWritesExactlyTheRecordsTheDomainPageAsksFor(): void
    {
        foreach (['example.com' => ['example.com', ''], 'mail.example.com' => ['example.com', 'mail']] as $name => [$zone, $host]) {
            [$tenant, $domain] = $this->domain($name);
            // checked, so DMARC is known to be missing rather than pending
            $this->services->mailDomainService()->check($this->operatorActor(), $tenant->publicId, $domain->publicId);
            $records = $this->services->mailDomainService()->dnsRecords($domain);
            $needs = $this->services->domainConnect()->needs($domain, $records);
            self::assertSame(array_values(array_diff(DomainConnectTemplate::GROUPS, ['dkim'])), $needs['groups'], 'Nothing is published yet: every group but dkim');
            $rendered = DomainConnectTemplate::load()->render($zone, $host, $needs['groups'], $needs['variables']);

            $expected = [];
            foreach ($records as $r) {
                $expected[] = $r['type'] . ' ' . $r['name'] . ' ' . ($r['purpose'] === 'spf' ? 'SPF' : $r['value']);
            }
            $written = array_map(static fn (array $r): string => $r['type'] . ' ' . $r['name'] . ' ' . ($r['group'] === 'spf' ? 'SPF' : $r['value']), $rendered);
            sort($expected);
            sort($written);
            self::assertSame($expected, $written, $name);
            $spf = array_values(array_filter($rendered, static fn (array $r): bool => $r['group'] === 'spf'))[0];
            self::assertStringContainsString('include:amazonses.com', $spf['value'], 'what the SPF check looks for');
        }
    }

    public function testAProviderThatSupportsTheTemplateGetsASignedLinkWithEveryMissingRecord(): void
    {
        [$tenant, $domain, $secret, $path] = $this->domain();
        $this->provider->provider($this->dns, 'example.com');

        $answer = $this->http('POST', $path, $secret);
        self::assertSame(200, $answer->status, $answer->body);
        $this->assertMatchesResponseSchema('mail_domains.dns_connect', 200, $answer->data());
        $plan = $answer->data();
        self::assertSame(['ready', null, ['id' => 'dns-provider.example', 'name' => 'Example DNS'], 'example.com', ''], [$plan['status'], $plan['reason'], $plan['provider'], $plan['zone'], $plan['host']]);
        self::assertSame(['mx', 'spf', 'dmarc', 'srv'], $plan['groups']);
        self::assertCount(6, $plan['records']);
        self::assertSame([], $plan['by_hand']);
        self::assertStringContainsString('MX records are replaced only when you confirm', $plan['detail']);
        $page = "https://app.mailkern.example/tenants/{$tenant->publicId}/mail-domains/{$domain->publicId}/dns-connect/done";
        self::assertSame($page, $plan['returns_to']);

        $url = (string) $plan['apply_url'];
        self::assertStringStartsWith(FakeDomainConnectHttp::SYNC . '/v2/domainTemplates/providers/mailkern.com/services/mail/apply?', $url);
        $query = (string) parse_url($url, PHP_URL_QUERY);
        parse_str($query, $params);
        self::assertSame('example.com', $params['domain']);
        self::assertArrayNotHasKey('host', $params, 'the zone itself');
        self::assertArrayNotHasKey('state', $params, 'Cloudflare ignores state');
        self::assertSame(['mx.mailkern.example', 'mail.mailkern.example', $page], [$params['mxhost'], $params['clienthost'], $params['redirect_uri']]);
        self::assertStringNotContainsString('dkim', $url, 'the DKIM records no mail uses are not asked for (#1863)');
        $signer = DomainConnectSigner::fromSetting((string) self::$pem, '_dcpubkeyv1');
        self::assertTrue(DomainConnectSigner::verify(substr($query, 0, (int) strpos($query, '&key=')), (string) $params['sig'], $signer->publicKeyRecords()));
        self::assertMatchesRegularExpression('/&key=_dcpubkeyv1&sig=[^&]+$/', $query);

        // Discovery went where the domain's record pointed, pinned to the checked address; the check ran first.
        self::assertSame([
            'https://' . FakeDomainConnectHttp::API . '/v2/example.com/settings',
            'https://' . FakeDomainConnectHttp::API . '/v2/domainTemplates/providers/mailkern.com/services/mail',
        ], array_column($this->provider->requests, 'url'));
        self::assertSame([FakeDomainConnectHttp::IP], array_values(array_unique(array_column($this->provider->requests, 'ip'))));
        self::assertContains('TXT _dmarc.example.com', $this->dns->lookups);
        $audit = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'mail_domain.dns_connect'"), true);
        self::assertSame(['status' => 'ready', 'reason' => null, 'provider' => 'dns-provider.example', 'groups' => ['mx', 'spf', 'dmarc', 'srv']], $audit);

        // The signing key is in no answer and no row.
        $body = (string) preg_replace('/-----[A-Z ]+-----|\s+/', '', (string) self::$pem);
        foreach (['audit_events', 'mail_domains', 'mail_domain_records', 'mail_dkim_keys'] as $table) {
            foreach ($this->db->rows("SELECT * FROM $table") as $row) {
                self::assertStringNotContainsString(substr($body, 40, 40), (string) json_encode($row), $table);
            }
        }
        self::assertStringNotContainsString(substr($body, 40, 40), $answer->body);
    }

    public function testADomainBelowItsZoneIsAppliedAsAHostOfTheZone(): void
    {
        [, , $secret, $path] = $this->domain('mail.example.com');
        $this->provider->provider($this->dns, 'example.com');
        $plan = $this->http('POST', $path, $secret)->data();
        self::assertSame(['ready', 'example.com', 'mail'], [$plan['status'], $plan['zone'], $plan['host']]);
        parse_str((string) parse_url((string) $plan['apply_url'], PHP_URL_QUERY), $params);
        self::assertSame(['example.com', 'mail'], [$params['domain'], $params['host']]);
        self::assertContains('_dmarc.mail.example.com', array_column($plan['records'], 'name'));
        self::assertSame(['TXT _domainconnect.mail.example.com', 'TXT _domainconnect.example.com'], array_values(array_filter($this->dns->lookups, static fn (string $l): bool => str_contains($l, '_domainconnect'))));
    }

    public function testOnlyTheMissingGroupsAreAskedForAndNothingWhenAllAreFound(): void
    {
        [, $domain, $secret, $path] = $this->domain();
        $this->provider->provider($this->dns, 'example.com');
        $this->publishAll($domain, ['dkim', 'srv']);
        $plan = $this->http('POST', $path, $secret)->data();
        self::assertSame(['srv'], $plan['groups']);
        self::assertSame(['srv', 'srv', 'srv'], array_column($plan['records'], 'group'));
        parse_str((string) parse_url((string) $plan['apply_url'], PHP_URL_QUERY), $params);
        self::assertSame('srv', $params['groupId']);
        self::assertArrayNotHasKey('mxhost', $params, 'only the variables of the groups applied');

        // Everything but Mailkern's own DKIM records: nothing to add (#1863).
        $this->publishAll($domain, ['dkim']);
        $calls = count($this->provider->requests);
        $done = $this->http('POST', $path, $secret);
        $this->assertMatchesResponseSchema('mail_domains.dns_connect', 200, $done->data());
        self::assertSame(['unavailable', 'nothing_to_apply', null], [$done->data()['status'], $done->data()['reason'], $done->data()['apply_url']]);
        self::assertStringContainsString('nothing to add', $done->data()['detail']);
        self::assertSame($calls, count($this->provider->requests), 'no provider is asked when nothing is missing');
    }

    public function testAWrongDmarcRecordAndTheMxOfADomainWithoutInboundMailAreLeftByHand(): void
    {
        [, $domain, $secret, $path] = $this->domain('example.com', inbound: false);
        $this->provider->provider($this->dns, 'example.com');
        $this->publishAll($domain, ['mx', 'dmarc']);
        $this->dns->publish('_dmarc.example.com', 'TXT', ['v=DMARC1; p=none', 'v=DMARC1; p=reject']);
        $plan = $this->http('POST', $path, $secret)->data();
        self::assertSame(['unavailable', 'nothing_to_apply'], [$plan['status'], $plan['reason']]);
        self::assertSame(['mx', 'dmarc'], array_column($plan['by_hand'], 'purpose'));
        self::assertStringContainsString('two DMARC records count as none', $plan['by_hand'][1]['reason']);

        $this->dns->publish('example.com', 'TXT', []);
        $plan = $this->http('POST', $path, $secret)->data();
        self::assertSame(['ready', ['spf']], [$plan['status'], $plan['groups']]);
        self::assertSame(DomainConnect::SPF_NOTE, $plan['records'][0]['note']);
        self::assertCount(2, $plan['by_hand']);
    }

    public function testEveryReasonTheProviderCannotDoItLeavesTheRecordsToAddByHand(): void
    {
        [$tenant, $domain, $secret, $path] = $this->domain();
        $reason = function () use ($secret, $path): array {
            $answer = $this->http('POST', $path, $secret);
            self::assertSame(200, $answer->status, $answer->body);
            $this->assertMatchesResponseSchema('mail_domains.dns_connect', 200, $answer->data());
            self::assertNull($answer->data()['apply_url']);
            return [$answer->data()['reason'], $answer->data()['detail']];
        };

        [$code, $detail] = $reason();
        self::assertSame('no_provider', $code);
        self::assertStringContainsString('does not offer Domain Connect', $detail);
        self::assertSame([], $this->provider->requests);

        // A _domainconnect record whose provider does not hold the zone (404) is not a provider for it.
        $this->dns->publish('_domainconnect.example.com', 'TXT', ['api.elsewhere.example'])->publish('api.elsewhere.example', 'A', ['203.0.113.30']);
        $this->provider->answer('https://api.elsewhere.example/v2/example.com/settings', 404);
        self::assertSame('no_provider', $reason()[0]);

        $this->provider->down('https://api.elsewhere.example/v2/example.com/settings');
        self::assertSame('provider_unreachable', $reason()[0]);

        // A record that points at a private address is refused before any request.
        $this->dns->publish('api.elsewhere.example', 'A', ['10.0.0.5']);
        $before = count($this->provider->requests);
        [$code, $detail] = $reason();
        self::assertSame('provider_unreachable', $code);
        self::assertStringContainsString('private or reserved address', $detail);
        self::assertSame($before, count($this->provider->requests));

        $this->dns->fail('_domainconnect.example.com', 'TXT');
        self::assertSame('provider_unreachable', $reason()[0]);

        $this->provider->provider($this->dns, 'example.com', settings: ['urlSyncUX' => null]);
        self::assertSame('sync_not_offered', $reason()[0]);

        $this->provider->provider($this->dns, 'example.com', template: false);
        [$code, $detail] = $reason();
        self::assertSame('template_not_supported', $code);
        self::assertStringContainsString('Example DNS offers Domain Connect, but has not enabled', $detail);

        $this->provider->provider($this->dns, 'example.com', settings: ['urlAPI' => 'http://api.dns-provider.example']);
        self::assertSame('provider_unreachable', $reason()[0], 'only https');
        self::assertSame(8, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mail_domain.dns_connect'"));
    }

    public function testWithoutASigningKeyItIsOffAndAsksNoOne(): void
    {
        $this->configure([]);
        [, , $secret, $path] = $this->domain();
        $answer = $this->http('POST', $path, $secret);
        $this->assertMatchesResponseSchema('mail_domains.dns_connect', 200, $answer->data());
        self::assertSame(['unavailable', 'not_configured'], [$answer->data()['status'], $answer->data()['reason']]);
        self::assertSame([], $this->dns->lookups, 'no check, no discovery');
        self::assertSame([], $this->provider->requests);
    }

    public function testScopesTenantsAndDeletedDomains(): void
    {
        [$tenant, $domain, , $path] = $this->domain();
        $reader = $this->key($tenant, [Scope::MAIL_DOMAINS_READ])['secret'];
        $refused = $this->http('POST', $path, $reader);
        self::assertSame([403, 'missing_scope'], [$refused->status, $refused->data()['code']]);
        $this->assertMatchesResponseSchema('mail_domains.dns_connect', 403, $refused->data());
        $stranger = $this->key($this->tenant('Other'), Scope::ALL)['secret'];
        self::assertSame(404, $this->http('POST', $path, $stranger)->status);
        $this->services->mailDomainService()->delete($this->operatorActor(), $tenant->publicId, $domain->publicId);
        $deleted = $this->http('POST', $path, $this->key($tenant, Scope::ALL)['secret']);
        self::assertSame([409, 'deleted'], [$deleted->status, $deleted->data()['code']]);
        $this->assertMatchesResponseSchema('mail_domains.dns_connect', 409, $deleted->data());
    }

    public function testTheMcpToolGivesTheSameLink(): void
    {
        [$tenant, $domain] = $this->domain();
        $this->provider->provider($this->dns, 'example.com');
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $tools = array_column($this->rpc(Actor::system(), 'tools/list')['result']['tools'], null, 'name');
        self::assertArrayHasKey('mail_domains_dns_connect', $tools);
        self::assertSame(['tenant', 'mail_domain'], $tools['mail_domains_dns_connect']['inputSchema']['required'] ?? null);
        $result = $this->rpc($owner, 'tools/call', ['name' => 'mail_domains_dns_connect', 'arguments' => ['tenant' => $tenant->publicId, 'mail_domain' => $domain->publicId]])['result'];
        self::assertFalse($result['isError'], json_encode($result));
        self::assertSame('ready', $result['structuredContent']['status']);
        self::assertStringStartsWith(FakeDomainConnectHttp::SYNC . '/v2/', $result['structuredContent']['apply_url']);
        $viewer = $this->actorFor($this->member($tenant, 'viewer'));
        self::assertSame('missing_scope', $this->rpc($viewer, 'tools/call', ['name' => 'mail_domains_dns_connect', 'arguments' => ['tenant' => $tenant->publicId, 'mail_domain' => $domain->publicId]])['result']['structuredContent']['code']);
    }

    public function testThePageSendsTheOwnerToTheProviderAndChecksOnTheWayBack(): void
    {
        [$tenant, $domain] = $this->domain();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/mail-domains/{$domain->publicId}";
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(1, $page->query('//*[@data-dns-connect]//form[@data-dns-connect-form]')->length);
        self::assertSame("$at/dns-connect", $page->query('//form[@data-dns-connect-form]/@action')->item(0)?->nodeValue);
        self::assertStringContainsString('never gets a password or key for your DNS', (string) $page->query('//*[@data-dns-connect]')->item(0)?->textContent);

        // Not supported: back to the page, which says why; the records stay to copy.
        $back = $this->browser($owner, 'POST', "$at/dns-connect");
        self::assertSame([303, $at], [$back->status, $back->headers['Location'] ?? null]);
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertStringContainsString('does not offer Domain Connect', (string) $page->query('//*[@data-toast="error"]')->item(0)?->textContent);
        self::assertGreaterThan(0, $page->query('//tr[@data-dns-record]')->length);

        // Supported: straight to the provider's page.
        $this->provider->provider($this->dns, 'example.com');
        $away = $this->browser($owner, 'POST', "$at/dns-connect");
        self::assertSame(303, $away->status);
        self::assertStringStartsWith(FakeDomainConnectHttp::SYNC . '/v2/domainTemplates/providers/mailkern.com/services/mail/apply?', (string) ($away->headers['Location'] ?? ''));

        // Cancelled at the provider.
        $cancelled = $this->browser($owner, 'GET', "$at/dns-connect/done", query: ['error' => 'access_denied', 'error_description' => 'user_cancel']);
        self::assertSame([303, $at], [$cancelled->status, $cancelled->headers['Location'] ?? null]);
        self::assertStringContainsString('Nothing was changed', (string) $this->dom($this->browser($owner, 'GET', $at))->query('//*[@data-toast="error"]')->item(0)?->textContent);

        // Applied: the provider added everything; the way back checks and the button goes.
        $this->publishAll($domain);
        $this->browser($owner, 'GET', "$at/dns-connect/done");
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertStringContainsString('found every one', (string) $page->query('//*[@data-toast="ok"]')->item(0)?->textContent);
        self::assertSame('complete', $page->query('//*[@data-dns-status]/@data-dns-status')->item(0)?->nodeValue);
        self::assertSame(0, $page->query('//*[@data-dns-connect]')->length);

        // A viewer has no button and cannot start it.
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));
        $this->dns->remove('_dmarc.example.com', 'TXT');
        $this->services->mailDomainService()->check($this->operatorActor(), $tenant->publicId, $domain->publicId);
        self::assertSame(0, $this->dom($this->browser($viewer, 'GET', $at))->query('//*[@data-dns-connect]')->length);
        $before = (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mail_domain.dns_connect'");
        $this->browser($viewer, 'POST', "$at/dns-connect");
        self::assertSame($before, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mail_domain.dns_connect'"));
    }

    public function testWithoutASigningKeyThePageHasNoButton(): void
    {
        $this->configure([]);
        [$tenant, $domain] = $this->domain();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        self::assertSame(0, $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/mail-domains/{$domain->publicId}"))->query('//*[@data-dns-connect]')->length);
    }

    /** @return array<string, mixed> */
    private function rpc(Actor $actor, string $method, array $params = []): array
    {
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => $method, 'params' => $params], $actor);
        self::assertIsArray($answer);
        return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true, 64, JSON_THROW_ON_ERROR);
    }
}
