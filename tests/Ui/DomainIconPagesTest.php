<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Fakes\FakeLogoDev;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Ui\DomainIconPages;

/**
 * "Domain icons" of a tenant (#1425, S1): the privacy statement beside the switch and the attribution note, a key saved
 * and never written back into the page (not even after a refusal), a publishable key refused under its field, a change
 * made meanwhile, and the key removed.
 */
final class DomainIconPagesTest extends AppTestCase
{
    private FakeLogoDev $logoDev;
    private string $canary;

    protected function setUp(): void
    {
        parent::setUp();
        $this->canary = 'sk_' . bin2hex(random_bytes(16));
        $this->logoDev = new FakeLogoDev();
        $this->logoDev->accounts[$this->canary] = ['plan' => 'community', 'remaining' => 480, 'allowance' => 500, 'renews_at' => '2027-01-01T00:00:00Z'];
        $this->services->useLogoDevAccount($this->logoDev);
    }

    /** @return list<string> */
    private function values(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->nodeValue)), iterator_to_array($x->query($query) ?: []));
    }

    public function testAnOwnerReadsWhatIsSentTurnsItOnWithAKeyAndRemovesTheKey(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/domain-icons";

        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['Domain icons'], $this->values($page, '//*[@data-tenant-tabs]/a[@aria-current="page"]'));
        self::assertSame(['no'], $this->values($page, '//*[@data-domain-icons]/@data-active'));
        self::assertStringStartsWith('On, but nothing is looked up until you add your logo.dev secret key', $this->values($page, '//*[@data-icons-state]')[0]);
        $privacy = $this->values($page, '//*[@data-privacy]')[0];
        foreach (['sends the domain names of the people you get mail from and of your contacts to logo.dev', 'in the USA', 'records each domain looked up with the time', 'No address, name or message is sent', "Logo.dev's DPA"] as $words) {
            self::assertStringContainsString($words, $privacy);
        }
        self::assertSame(['https://www.logo.dev/legal/dpa'], $this->values($page, '//*[@data-privacy]//a[contains(., "DPA")]/@href'));
        self::assertStringContainsString('free Community plan, commercial use needs a public link to logo.dev', $this->values($page, '//*[@data-attribution]')[0]);
        self::assertSame(1, $page->query('//input[@name="enabled"][@checked]')->length, 'on until an owner turns it off (#2227)');
        self::assertSame(['400'], $this->values($page, '//input[@name="monthly_credit_cap"]/@value'));
        self::assertSame(['password'], $this->values($page, '//input[@name="key"]/@type'));
        self::assertSame(0, $page->query('//button[@data-key-remove]')->length, 'no key to remove yet');

        // a publishable key: refused under its field, the field empty again, nothing kept
        $refused = $this->browser($owner, 'POST', $at, ['enabled' => '1', 'monthly_credit_cap' => '400', 'key' => 'pk_' . bin2hex(random_bytes(8)), '_version' => '0']);
        self::assertSame(422, $refused->status, $refused->body);
        $page = $this->dom($refused);
        self::assertStringContainsString('publishable key (pk_)', $this->values($page, '//*[@data-error-for="key"]')[0]);
        self::assertSame([''], $this->values($page, '//input[@name="key"]/@value'));
        self::assertSame(1, $page->query('//input[@name="enabled"][@checked]')->length, 'the switch as it was sent');

        // a cap that is not a number, with the right key: refused under the cap, and the key is not written back
        $refused = $this->browser($owner, 'POST', $at, ['enabled' => '1', 'monthly_credit_cap' => 'lots', 'key' => $this->canary, '_version' => '0']);
        self::assertSame(422, $refused->status);
        self::assertStringNotContainsString($this->canary, $refused->body);
        self::assertStringContainsString('whole number of credits', $this->values($this->dom($refused), '//*[@data-error-for="monthly_credit_cap"]')[0]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenant_domain_icons'));

        $saved = $this->browser($owner, 'POST', $at, ['enabled' => '1', 'monthly_credit_cap' => '200', 'key' => $this->canary, '_version' => '0']);
        self::assertSame(303, $saved->status, $saved->body);
        $shown = $this->browser($owner, 'GET', $at);
        self::assertStringNotContainsString($this->canary, $shown->body);
        $page = $this->dom($shown);
        self::assertSame(['yes'], $this->values($page, '//*[@data-domain-icons]/@data-active'));
        self::assertStringStartsWith('A key is set, since', $this->values($page, '//*[@data-key-state]')[0]);
        self::assertStringContainsString('by owner@example.com', $this->values($page, '//*[@data-key-state]')[0]);
        self::assertStringStartsWith('Community plan, 480 credits left', $this->values($page, '//*[@data-account]')[0]);
        self::assertSame(['0 of 200'], $this->values($page, '//*[@data-credits-spent]'));
        self::assertSame([''], $this->values($page, '//input[@name="key"]/@value'));
        self::assertSame(['Replace the logo.dev secret key'], $this->values($page, '//label[@for="f-key"]'));

        // saved again with the key field empty: the key stays
        self::assertSame(303, $this->browser($owner, 'POST', $at, ['enabled' => '1', 'monthly_credit_cap' => '', '_version' => '1'])->status);
        $row = $this->db->row('SELECT monthly_credit_cap, key_sealed FROM tenant_domain_icons') ?? [];
        self::assertNull($row['monthly_credit_cap'], 'an empty cap is up to what logo.dev allows');
        self::assertNotNull($row['key_sealed'], 'the key is kept');
        self::assertCount(1, $this->logoDev->asked, 'a save without a key asks logo.dev nothing');

        // a stale form
        $stale = $this->browser($owner, 'POST', $at, ['enabled' => '0', 'monthly_credit_cap' => '', '_version' => '1']);
        self::assertSame(412, $stale->status);
        self::assertStringContainsString(DomainIconPages::STALE, $stale->body);

        $removed = $this->browser($owner, 'POST', "$at/key-remove");
        self::assertSame(303, $removed->status, $removed->body);
        self::assertNull($this->db->value('SELECT key_sealed FROM tenant_domain_icons'));
        $page = $this->dom($this->browser($owner, 'GET', $at));
        self::assertSame(['No key is set.'], $this->values($page, '//*[@data-key-state]'));
        self::assertStringStartsWith('On, but nothing is looked up until you add your logo.dev secret key', $this->values($page, '//*[@data-icons-state]')[0]);
    }

    public function testOnlyOwnersReachThePage(): void
    {
        $tenant = $this->tenant('Acme');
        $at = "/tenants/{$tenant->publicId}/domain-icons";
        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($tenant, $role, "$role@example.com"));
            self::assertSame(403, $this->browser($session, 'GET', $at)->status, $role);
            self::assertSame(403, $this->browser($session, 'POST', $at, ['enabled' => '1', 'key' => $this->canary, '_version' => '0'])->status, $role);
            self::assertSame(403, $this->browser($session, 'POST', "$at/key-remove")->status, $role);
        }
        self::assertSame([], $this->logoDev->asked);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenant_domain_icons'));
    }
}
