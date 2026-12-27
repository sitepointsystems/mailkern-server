<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\DomainIcons\DomainIconService;
use Mailkern\MailServer\InternalApi;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeLogoDev;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;

/**
 * Whose key a tenant's domain icons run on (#2227): a tenant that never chose runs on the platform operator's key while
 * that is on; one that switched icons off is on neither; one with a key of its own stays on its own account, also when
 * logo.dev refused that key. mk-mail's list, the operator's count, the API and the page all say the same. That a tenant
 * is shown only the icons of its own senders and contacts is Go's TestDomainIconsSharedStoreAnswersOnlyOwnReferences.
 */
final class DomainIconsDefaultTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';

    private FakeMailboxData $mail;
    private string $operatorKey;
    private string $tenantKey;
    private int $stores = 0;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $this->operatorKey = 'sk_' . bin2hex(random_bytes(16));
        $this->tenantKey = 'sk_' . bin2hex(random_bytes(16));
        $logoDev = new FakeLogoDev();
        foreach ([$this->operatorKey, $this->tenantKey] as $key) {
            $logoDev->accounts[$key] = ['plan' => 'community', 'remaining' => 500, 'allowance' => 500, 'renews_at' => '2027-01-01T00:00:00Z'];
        }
        $this->services->useLogoDevAccount($logoDev);
        $this->mail = new FakeMailboxData();
        $this->services->useMailboxData($this->mail);
    }

    public function testWhoRunsOnWhichKey(): void
    {
        $never = $this->withStore('Never Co');
        $off = $this->withStore('Off Co');
        $own = $this->withStore('Own Co');
        $refused = $this->withStore('Refused Co');
        $other = $this->withStore('Other Co');
        $otherOff = $this->withStore('Other Off Co');
        self::assertSame(200, $this->patch($off, ['enabled' => false])->status);
        self::assertSame(200, $this->patch($own, ['enabled' => true, 'key' => $this->tenantKey])->status);
        self::assertSame(200, $this->patch($refused, ['key' => $this->tenantKey])->status);
        self::assertSame(204, $this->report($refused, ['key_refused' => true])->status);
        self::assertSame(200, $this->patch($other, ['monthly_credit_cap' => 100])->status);
        self::assertSame(200, $this->patch($otherOff, ['enabled' => false, 'monthly_credit_cap' => 100])->status);
        $suspended = $this->withStore('Suspended Co');
        $this->db->execute("UPDATE tenants SET status = 'suspended' WHERE id = ?", [$suspended->id]);
        $this->tenant('No mail Co');
        $all = [$never, $off, $own, $refused, $other, $otherOff];

        // the platform off: only the own key runs
        self::assertSame([$own->publicId => 'tenant'], $this->listed());
        self::assertSame([false, false, false, false, false, false], array_map(fn (Tenant $t): bool => $this->get($t)['shared_account'], $all));

        $this->platform(['enabled' => true, 'key' => $this->operatorKey]);
        self::assertSame([$never->publicId => 'operator', $own->publicId => 'tenant', $other->publicId => 'operator'], $this->listed());
        self::assertSame([true, false, false, false, true, false], array_map(fn (Tenant $t): bool => $this->get($t)['shared_account'], $all));
        self::assertSame([true, false, true, true, true, false], array_map(fn (Tenant $t): bool => $this->get($t)['enabled'], $all));
        self::assertSame(2, $this->call($this->operatorActor(), 'platform_domain_icons.get')->body['tenants_on_key']);
        self::assertSame(404, $this->internal('POST', "/internal/v1/domain-icons/{$never->publicId}/key")->status, 'no key of its own to hand over');

        $page = $this->browser($this->signIn($this->member($never, 'owner', 'never@example.com')), 'GET', "/tenants/{$never->publicId}/domain-icons")->body;
        self::assertStringContainsString('data-shared-account', $page);
        self::assertMatchesRegularExpression('/name="enabled" value="1" checked/', $page);
        $page = $this->browser($this->signIn($this->member($off, 'owner', 'off@example.com')), 'GET', "/tenants/{$off->publicId}/domain-icons")->body;
        self::assertStringNotContainsString('data-shared-account', $page);
        self::assertDoesNotMatchRegularExpression('/name="enabled" value="1" checked/', $page);

        // the platform off again
        $this->platform(['enabled' => false], 1);
        self::assertSame([$own->publicId => 'tenant'], $this->listed());
    }

    public function testATenantThatNeverChoseSwitchesOffAndOn(): void
    {
        $this->platform(['enabled' => true, 'key' => $this->operatorKey]);
        $tenant = $this->withStore('Never Co');

        // a run's counts are kept, and are not a choice
        self::assertSame(204, $this->report($tenant, ['icons_found' => 4])->status);
        $after = $this->get($tenant);
        self::assertSame([true, true, 4, 0, null, null], [$after['enabled'], $after['shared_account'], $after['status']['icons_found'], $after['version'], $after['updated_at'], $after['updated_by']]);
        self::assertSame([$tenant->publicId => 'operator'], $this->listed());

        $off = $this->patch($tenant, ['enabled' => false]);
        self::assertSame([200, false, false, 1, 400], [$off->status, $off->data()['enabled'], $off->data()['shared_account'], $off->data()['version'], $off->data()['monthly_credit_cap']], $off->body);
        self::assertSame([], $this->listed());
        self::assertSame(204, $this->report($tenant, ['icons_found' => 4])->status, 'a run that was under way');
        self::assertFalse($this->get($tenant)['enabled'], 'a report does not switch it on');
        $on = $this->patch($tenant, ['enabled' => true], 1);
        self::assertSame([200, true], [$on->status, $on->data()['shared_account']]);
        self::assertSame([$tenant->publicId => 'operator'], $this->listed());
        self::assertSame(['domain_icons.disabled', 'domain_icons.enabled'], $this->db->column("SELECT action FROM audit_events WHERE action LIKE 'domain_icons.%' ORDER BY id"));

        // a key of its own, then removed again
        self::assertSame(200, $this->patch($tenant, ['key' => $this->tenantKey], 2)->status);
        self::assertSame([$tenant->publicId => 'tenant'], $this->listed());
        $removed = $this->http('DELETE', "/v1/tenants/{$tenant->publicId}/domain-icons/key", $this->iconKey($tenant));
        self::assertSame([200, true], [$removed->status, $removed->data()['shared_account']]);
    }

    public function testThePageKeepsTheSwitchItShowed(): void
    {
        $this->platform(['enabled' => true, 'key' => $this->operatorKey]);
        $tenant = $this->withStore('Never Co');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/domain-icons";
        self::assertSame(303, $this->browser($owner, 'POST', $at, ['enabled' => '1', 'monthly_credit_cap' => '400', 'never_look_up' => 'partner.example.com', '_version' => '0'])->status);
        self::assertSame([$tenant->publicId => 'operator'], $this->listed(), 'the list saved, the switch as it was shown');
        self::assertStringContainsString("shared logo.dev account.", html_entity_decode($this->browser($owner, 'GET', $at)->body, ENT_QUOTES));
        self::assertSame(303, $this->browser($owner, 'POST', $at, ['monthly_credit_cap' => '400', 'never_look_up' => 'partner.example.com', '_version' => '1'])->status);
        self::assertSame([], $this->listed(), 'the box not ticked');
    }

    public function testRemoveIconsAndAnEraseReachATenantThatNeverChose(): void
    {
        $this->platform(['enabled' => true, 'key' => $this->operatorKey]);
        $tenant = $this->withStore('Never Co');
        $this->mail->answer(DomainIconService::REMOVE_CALL, 200, ['icons_removed' => 2]);
        $done = $this->http('POST', "/v1/tenants/{$tenant->publicId}/domain-icons/remove-icons", $this->iconKey($tenant), ['confirm' => true]);
        self::assertSame([200, false], [$done->status, $done->data()['enabled']], $done->body);
        self::assertSame([], $this->listed(), 'switched off, so no run fetches them again');

        $erased = $this->withStore('Erased Co');
        $op = $this->operatorSession();
        $path = "/v1/tenants/{$erased->publicId}";
        self::assertSame(200, $this->httpAs($op, 'DELETE', $path)->status);
        $this->mail->answer(DomainIconService::REMOVE_CALL, 200, ['icons_removed' => 1]);
        $preview = $this->httpAs($op, 'POST', "$path/permanent-delete/preview");
        self::assertSame(204, $this->httpAs($op, 'DELETE', "$path/permanent", headers: ['Mailkern-Confirm' => $preview->data()['confirm_token']])->status);
        self::assertCount(2, array_filter($this->mail->calls, static fn (array $c): bool => $c[0] === DomainIconService::REMOVE_CALL));
    }

    private function withStore(string $name): Tenant
    {
        $tenant = $this->tenant($name);
        $this->db->execute('UPDATE tenants SET mail_store_id = ? WHERE id = ?', [sprintf('%08d-0000-4000-8000-000000000000', ++$this->stores), $tenant->id]);
        return $tenant;
    }

    /** @param array<string, mixed> $body */
    private function platform(array $body, int $version = 0): void
    {
        $saved = $this->call($this->operatorActor(), 'platform_domain_icons.update', [], [], $body, ['if-match' => "\"v$version\""]);
        self::assertSame(200, $saved->status, (string) json_encode($saved->body));
    }

    /** @return array<string, string> the tenants mk-mail is given, each with the account it runs on */
    private function listed(): array
    {
        return array_column($this->internal('GET', '/internal/v1/domain-icons/tenants')->data()['tenants'], 'account', 'tenant');
    }

    /** @param array<string, mixed> $body */
    private function patch(Tenant $tenant, array $body, int $version = 0): Response
    {
        return $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/domain-icons", $this->iconKey($tenant), $body, ['If-Match' => "\"v$version\""]);
    }

    /** @return array<string, mixed> */
    private function get(Tenant $tenant): array
    {
        $r = $this->http('GET', "/v1/tenants/{$tenant->publicId}/domain-icons", $this->iconKey($tenant));
        $this->assertMatchesResponseSchema('domain_icons.get', 200, $r->data());
        return $r->data();
    }

    /** @param array<string, mixed> $with */
    private function report(Tenant $tenant, array $with): Response
    {
        return $this->internal('POST', "/internal/v1/domain-icons/{$tenant->publicId}/status", $with + ['icons_found' => 0, 'domains_without_logo' => 0, 'spent' => 0, 'key_refused' => false, 'paused_until' => null, 'paused_reason' => null]);
    }

    private function iconKey(Tenant $tenant): string
    {
        return $this->key($tenant, [Scope::DOMAIN_ICONS_READ, Scope::DOMAIN_ICONS_WRITE], 'Icon key ' . bin2hex(random_bytes(3)))['secret'];
    }

    /** @param array<string, mixed>|null $body */
    private function internal(string $method, string $path, ?array $body = null): Response
    {
        $headers = ['authorization' => 'Bearer ' . self::TOKEN, 'content-type' => 'application/json'];
        $raw = $body === null ? '' : json_encode($body, JSON_THROW_ON_ERROR);
        return $this->services->httpKernel()->handle(new Request($method, $path, 'int-' . bin2hex(random_bytes(4)), $headers, [], $raw, [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
    }
}
