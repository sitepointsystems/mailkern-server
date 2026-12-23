<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Kernel\Services;
use Mailkern\MailServer\DomainIcons\DomainIconService;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeLogoDev;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;

/**
 * Remove icons (#1495, decision 5 of the plan "Mailkern: domain icons from logo.dev" and the owner's answer A to
 * question 2310): an owner removes the icons stored for the tenant, which turns the setting off in the same step;
 * mk-mail deletes them (its own tests show nothing is left on disk); the audit has the count and no domain. A
 * tenant's permanent erase removes them too, first. mk-mail is a fake here.
 */
final class DomainIconsRemoveTest extends AppTestCase
{
    private const string STORE = '00000007-0000-4000-8000-000000000000';

    private FakeMailboxData $mail;
    private string $secretKey;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith([]), $this->clock);
        $this->secretKey = 'sk_' . bin2hex(random_bytes(16));
        $logoDev = new FakeLogoDev();
        $logoDev->accounts[$this->secretKey] = ['plan' => 'community', 'remaining' => 500, 'allowance' => 500, 'renews_at' => '2027-01-01T00:00:00Z'];
        $this->services->useLogoDevAccount($logoDev);
        $this->mail = new FakeMailboxData();
        $this->services->useMailboxData($this->mail);
    }

    public function testRemovingTurnsItOffAndHasTheMailServerDeleteThem(): void
    {
        [$tenant, $secret] = $this->withIcons(3);
        $path = "/v1/tenants/{$tenant->publicId}/domain-icons/remove-icons";

        // an explicit confirm, or nothing happens
        foreach ([[], ['confirm' => false]] as $body) {
            $unconfirmed = $this->http('POST', $path, $secret, $body);
            self::assertSame(422, $unconfirmed->status, $unconfirmed->body);
        }
        self::assertSame([], $this->mail->calls);
        self::assertTrue($this->setting($tenant)['enabled']);

        $this->mail->answer(DomainIconService::REMOVE_CALL, 200, ['icons_removed' => 3]);
        $done = $this->http('POST', $path, $secret, ['confirm' => true]);
        self::assertSame(200, $done->status, $done->body);
        $this->assertMatchesResponseSchema('domain_icons.remove_icons', 200, $done->data());
        self::assertSame([false, false, 0, 0, true], [$done->data()['enabled'], $done->data()['active'], $done->data()['status']['icons_found'], $done->data()['status']['domains_without_logo'], $done->data()['key']['set']]);
        self::assertSame([[DomainIconService::REMOVE_CALL, ['tenant_store_id' => self::STORE]]], $this->mail->calls, 'the store id only: no domain is sent');

        $events = $this->db->rows("SELECT action, detail FROM audit_events WHERE action IN ('domain_icons.disabled', 'domain_icons.removed') ORDER BY id");
        self::assertSame(['domain_icons.disabled', 'domain_icons.removed'], array_column($events, 'action'));
        self::assertSame(['icons' => 3], json_decode((string) $events[1]['detail'], true));
        self::assertStringNotContainsString('example', (string) json_encode($events));

        // again: nothing is on any more, and the call is made once more (it removes whatever is left)
        $this->mail->answer(DomainIconService::REMOVE_CALL, 200, ['icons_removed' => 0]);
        self::assertSame(200, $this->http('POST', $path, $secret, ['confirm' => true])->status);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'domain_icons.disabled'"));
    }

    public function testOwnersOnlyAndAnotherTenantIsNotFound(): void
    {
        [$tenant] = $this->withIcons(2);
        $path = "/v1/tenants/{$tenant->publicId}/domain-icons/remove-icons";
        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($tenant, $role, "$role@example.com"));
            self::assertSame(403, $this->httpAs($session, 'POST', $path, ['confirm' => true])->status, $role);
            self::assertSame(403, $this->browser($session, 'POST', "/tenants/{$tenant->publicId}/domain-icons/remove-icons", ['confirm' => '1'])->status, $role);
        }
        $readOnly = $this->key($tenant, [Scope::DOMAIN_ICONS_READ], 'Reader')['secret'];
        self::assertSame(403, $this->http('POST', $path, $readOnly, ['confirm' => true])->status);
        $theirs = $this->key($this->tenant('Other'))['secret'];
        self::assertSame(404, $this->http('POST', $path, $theirs, ['confirm' => true])->status);
        self::assertSame([], $this->mail->calls);
        self::assertTrue($this->setting($tenant)['enabled']);
    }

    public function testAMailServerThatDoesNotAnswerRemovesNothingAndTheSettingStaysOff(): void
    {
        [$tenant, $secret] = $this->withIcons(3);
        $path = "/v1/tenants/{$tenant->publicId}/domain-icons/remove-icons";
        $this->mail->fail = true;
        $down = $this->http('POST', $path, $secret, ['confirm' => true]);
        self::assertSame([503, 'mail_server_unavailable'], [$down->status, $down->data()['code'] ?? null], $down->body);
        $this->mail->fail = false;
        $this->mail->answer(DomainIconService::REMOVE_CALL, 500, ['error' => 'unavailable']);
        self::assertSame(503, $this->http('POST', $path, $secret, ['confirm' => true])->status);
        $setting = $this->setting($tenant);
        self::assertSame([false, 3], [$setting['enabled'], $setting['status']['icons_found']], 'off, and the icons still counted: they are still there');
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'domain_icons.removed'"));
    }

    public function testThePageOffersItWhileIconsAreStoredWithItsNote(): void
    {
        [$tenant] = $this->withIcons(0);
        $session = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $page = "/tenants/{$tenant->publicId}/domain-icons";
        self::assertStringNotContainsString('data-remove-icons', $this->browser($session, 'GET', $page)->body, 'no icons stored: not offered');

        $this->db->execute('UPDATE tenant_domain_icons SET icons_found = 4 WHERE tenant_id = ?', [$tenant->id]);
        $shown = $this->browser($session, 'GET', $page);
        self::assertSame(200, $shown->status, $shown->body);
        self::assertStringContainsString('data-remove-icons-form', $shown->body);
        $text = html_entity_decode($shown->body, ENT_QUOTES);
        self::assertStringContainsString('Removing is permanent', $text);
        self::assertStringContainsString('Turning them on again looks every icon up anew, which spends logo.dev credits (or CDN requests) again.', $text);

        // the box not ticked: refused on the page, nothing removed
        $unticked = $this->browser($session, 'POST', "$page/remove-icons", []);
        self::assertSame(422, $unticked->status);
        self::assertStringContainsString('data-remove-error', $unticked->body);
        self::assertSame([], $this->mail->calls);

        $this->mail->answer(DomainIconService::REMOVE_CALL, 200, ['icons_removed' => 4]);
        $done = $this->browser($session, 'POST', "$page/remove-icons", ['confirm' => '1']);
        self::assertSame(303, $done->status, $done->body);
        self::assertCount(1, $this->mail->calls);
        $after = $this->browser($session, 'GET', $page);
        self::assertStringNotContainsString('data-remove-icons-form', $after->body, 'none stored any more: no longer offered');
        self::assertFalse($this->setting($tenant)['enabled']);
    }

    public function testErasingATenantRemovesItsIconsFirst(): void
    {
        [$tenant] = $this->withIcons(2);
        $op = $this->operatorSession();
        $path = "/v1/tenants/{$tenant->publicId}";
        self::assertSame(200, $this->httpAs($op, 'DELETE', $path)->status);

        // the mail server down: nothing is erased
        $this->mail->fail = true;
        $preview = $this->httpAs($op, 'POST', "$path/permanent-delete/preview");
        $refused = $this->httpAs($op, 'DELETE', "$path/permanent", headers: ['Mailkern-Confirm' => $preview->data()['confirm_token']]);
        self::assertSame(503, $refused->status, $refused->body);
        self::assertNotNull($this->db->value('SELECT id FROM tenants WHERE id = ?', [$tenant->id]));

        $this->mail->fail = false;
        $this->mail->answer(DomainIconService::REMOVE_CALL, 200, ['icons_removed' => 2]);
        $preview = $this->httpAs($op, 'POST', "$path/permanent-delete/preview");
        $gone = $this->httpAs($op, 'DELETE', "$path/permanent", headers: ['Mailkern-Confirm' => $preview->data()['confirm_token']]);
        self::assertSame(204, $gone->status, $gone->body);
        self::assertSame([[DomainIconService::REMOVE_CALL, ['tenant_store_id' => self::STORE]]], $this->mail->calls);
        self::assertNull($this->db->value('SELECT id FROM tenants WHERE id = ?', [$tenant->id]));

        // a tenant that never had the setting: mk-mail is not asked
        $plain = $this->tenant('Plain Co');
        $this->db->execute('UPDATE tenants SET mail_store_id = ? WHERE id = ?', ['00000008-0000-4000-8000-000000000000', $plain->id]);
        $this->httpAs($op, 'DELETE', "/v1/tenants/{$plain->publicId}");
        $preview = $this->httpAs($op, 'POST', "/v1/tenants/{$plain->publicId}/permanent-delete/preview");
        self::assertSame(204, $this->httpAs($op, 'DELETE', "/v1/tenants/{$plain->publicId}/permanent", headers: ['Mailkern-Confirm' => $preview->data()['confirm_token']])->status);
        self::assertCount(1, $this->mail->calls);
    }

    /**
     * A tenant with a mail store, domain icons on with its own key, and $count icons as the last run reported.
     *
     * @return array{0: Tenant, 1: string}
     */
    private function withIcons(int $count): array
    {
        $tenant = $this->tenant('Mail Co');
        $this->db->execute('UPDATE tenants SET mail_store_id = ? WHERE id = ?', [self::STORE, $tenant->id]);
        $secret = $this->key($tenant, [Scope::DOMAIN_ICONS_READ, Scope::DOMAIN_ICONS_WRITE], 'Icon key')['secret'];
        $set = $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/domain-icons", $secret, ['enabled' => true, 'key' => $this->secretKey], ['If-Match' => '"v0"']);
        self::assertSame(200, $set->status, $set->body);
        $this->db->execute('UPDATE tenant_domain_icons SET icons_found = ?, domains_without_logo = 1 WHERE tenant_id = ?', [$count, $tenant->id]);
        return [$tenant, $secret];
    }

    /** @return array<string, mixed> */
    private function setting(Tenant $tenant): array
    {
        return $this->services->domainIconService()->forTenant($tenant->id)->toApi($tenant->publicId, $this->clock->now());
    }
}
