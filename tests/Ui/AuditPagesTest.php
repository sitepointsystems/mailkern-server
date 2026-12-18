<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The audit log pages (work item #709, report 7 of the browser QA): filters for who, action, tenant and time, a search
 * across record and action, names with ids as secondary text, and each row opening the full entry.
 */
final class AuditPagesTest extends AppTestCase
{
    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    /** @return list<string> */
    private function actions(\DOMXPath $x): array
    {
        return $this->texts($x, '//tr[@data-row]//*[@data-action]');
    }

    public function testTheFiltersNarrowThePlatformLog(): void
    {
        $bossUser = $this->operator('boss@example.com');
        $op = $this->signIn($bossUser);
        $this->tick();
        $acme = $this->services->tenantService()->create($this->actorFor($bossUser), ['name' => 'Acme']);
        $this->tick();
        $other = $this->tenant('Other');
        $this->tick();
        $key = $this->key($acme, [Scope::AUDIT_READ], 'Reporting key');

        // the search finds an action by part of its name (it found nothing before #709)
        $search = $this->browser($op, 'GET', '/audit', query: ['q' => 'api_key']);
        self::assertSame(200, $search->status, $search->body);
        $page = $this->dom($search);
        self::assertSame(['api_key.created'], $this->actions($page));
        // a record by its id, shown by its name with the id under it, and its tenant by name
        $page = $this->dom($this->browser($op, 'GET', '/audit', query: ['q' => $key['id']]));
        self::assertSame(['Reporting key ' . $key['id']], $this->texts($page, '//tr[@data-row]//*[@data-record]'));
        self::assertSame(['Acme ' . $acme->publicId], $this->texts($page, '//tr[@data-row]//*[@data-tenant]'));

        // who: the sign-in, then the tenant and the platform's record of it (one moment, so in either order)
        $page = $this->dom($this->browser($op, 'GET', '/audit', query: ['actor' => 'boss@']));
        $actions = $this->actions($page);
        self::assertSame('user.signed_in', array_pop($actions));
        sort($actions);
        self::assertSame(['platform.tenant_created', 'tenant.created'], $actions);
        // a family of actions, and one action; the platform's own record says "Platform"
        $page = $this->dom($this->browser($op, 'GET', '/audit', query: ['action' => 'platform']));
        self::assertSame(['platform.tenant_created', 'platform.tenant_created'], $this->actions($page));
        self::assertSame(['Platform', 'Platform'], $this->texts($page, '//tr[@data-row]//*[@data-tenant]'));
        self::assertSame(['Other ' . $other->publicId, 'Acme ' . $acme->publicId], $this->texts($page, '//tr[@data-row]//*[@data-record]'));
        // the tenant filter lists tenants by name and narrows to one
        self::assertContains('Acme', $this->texts($page, '//select[@name="tenant"]/option'));
        $page = $this->dom($this->browser($op, 'GET', '/audit', query: ['tenant' => $other->publicId]));
        self::assertSame(['tenant.created'], $this->actions($page));
        self::assertSame([$other->publicId], $this->texts($page, '//select[@name="tenant"]/option[@selected]/@value'));
        // a time range, in UTC from the form's boxes
        $page = $this->dom($this->browser($op, 'GET', '/audit', query: ['since' => '2026-12-03T12:00:01', 'until' => '2026-12-03T12:00:02', 'action' => 'tenant']));
        self::assertSame(['tenant.created'], $this->actions($page), 'only Acme, made at 12:00:01');
        self::assertSame(['Acme ' . $acme->publicId], $this->texts($page, '//tr[@data-row]//*[@data-record]'));

        // every field error at once, under its field, and no list
        $bad = $this->browser($op, 'GET', '/audit', query: ['action' => 'Drop table', 'since' => '2026-12-04T00:00', 'until' => '2026-12-03T00:00']);
        self::assertSame(422, $bad->status);
        $x = $this->dom($bad);
        self::assertSame(['Action looks like "api_key.created", or "api_key" for every action on API keys.'], $this->texts($x, '//*[@data-error-for="action"]'));
        self::assertSame(['From must be before Until.'], $this->texts($x, '//*[@data-error-for="until"]'));
        self::assertSame(0, $x->query('//table')->length);
        // an over-long search is cut, never an error page
        self::assertSame(200, $this->browser($op, 'GET', '/audit', query: ['q' => str_repeat('a', 300)])->status);
    }

    public function testARowOpensTheFullEntry(): void
    {
        $op = $this->signIn($this->operator());
        $acme = $this->tenant('Acme');
        $key = $this->key($acme, [Scope::AUDIT_READ], 'Reporting key');
        $list = $this->dom($this->browser($op, 'GET', '/audit', query: ['action' => 'api_key.created']));
        $href = (string) $list->query('//tr[@data-row]//a[@data-open]/@href')->item(0)?->nodeValue;
        self::assertMatchesRegularExpression('#^/audit/aud_[0-9A-Z]{26}\?action=api_key.created$#', $href);

        $entry = $this->browser($op, 'GET', parse_url($href, PHP_URL_PATH), query: ['action' => 'api_key.created']);
        self::assertSame(200, $entry->status, $entry->body);
        $x = $this->dom($entry);
        self::assertSame(['api_key.created'], $this->texts($x, '//h1//*[@data-action]'));
        self::assertSame(['Reporting key ' . $key['id'] . ' api_key'], $this->texts($x, '//*[@data-entry]//*[@data-record]'));
        self::assertSame(['Acme ' . $acme->publicId], $this->texts($x, '//*[@data-entry]//*[@data-tenant]'));
        self::assertSame("/tenants/{$acme->publicId}", $x->query('//*[@data-entry]//a[@data-tenant-name]/@href')->item(0)?->nodeValue);
        self::assertSame(['name', 'scopes', 'domains'], $this->texts($x, '//*[@data-details]/*/@data-detail'));
        self::assertStringContainsString('audit:read', $this->texts($x, '//*[@data-detail="scopes"]//dd')[0] ?? '');
        self::assertSame('/audit?action=api_key.created', $x->query('//a[@data-back]/@href')->item(0)?->nodeValue, 'back to the same filters');
        self::assertSame(0, $x->query('//*[@data-kebab] | //main//form[@method="post"]')->length, 'read-only');

        self::assertSame(404, $this->browser($op, 'GET', '/audit/aud_00000000000000000000000000')->status);
        self::assertSame(404, $this->browser($op, 'GET', '/audit/not-an-id')->status);
    }

    public function testATenantsLogIsScopedToItAndOthersAreRefused(): void
    {
        $acme = $this->tenant('Acme');
        $other = $this->tenant('Other');
        $this->key($acme, [Scope::AUDIT_READ], 'Acme key');
        $this->key($other, [Scope::AUDIT_READ], 'Other key');
        $theirs = (string) $this->db->value("SELECT public_id FROM audit_events WHERE tenant_id = ? AND action = 'api_key.created'", [$other->id]);
        $mine = (string) $this->db->value("SELECT public_id FROM audit_events WHERE tenant_id = ? AND action = 'api_key.created'", [$acme->id]);
        $owner = $this->signIn($this->member($acme, 'owner', 'owner@example.com'));

        $page = $this->dom($this->browser($owner, 'GET', "/tenants/{$acme->publicId}/audit", query: ['action' => 'api_key']));
        self::assertSame(['api_key.created'], $this->actions($page));
        self::assertSame(0, $page->query('//select[@name="tenant"] | //th[normalize-space()="Tenant"]')->length, 'one tenant: no tenant filter or column');
        self::assertSame(200, $this->browser($owner, 'GET', "/tenants/{$acme->publicId}/audit/$mine")->status);
        // another tenant's entry does not exist here, not even under this tenant's address
        self::assertSame(404, $this->browser($owner, 'GET', "/tenants/{$acme->publicId}/audit/$theirs")->status);
        self::assertSame(404, $this->browser($owner, 'GET', "/tenants/{$other->publicId}/audit")->status);
        // the platform's log is for operators: 403, not "That did not work"
        foreach (['/audit', "/audit/$mine"] as $path) {
            $refused = $this->browser($owner, 'GET', $path);
            self::assertSame(403, $refused->status, $path);
            self::assertStringContainsString('Not allowed', $refused->body);
        }
    }
}
