<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Ui\UiRoutes;

/**
 * The visual pass over the shared components (work item #740), through the real kernel: the sidebar folded away
 * from the mk_nav cookie is drawn folded from the server, with the header's button saying so; an empty list says
 * what will show and offers the next step for the person's role; a state badge carries its dot.
 */
final class VisualPassPagesTest extends AppTestCase
{
    public function testTheFoldedSidebarIsDrawnFromItsCookie(): void
    {
        $op = $this->signIn($this->operator());

        $open = $this->dom($this->browser($op, 'GET', '/tenants'));
        self::assertSame(0, $open->query('/html[@data-nav-collapsed]')->length);
        self::assertSame('true', $open->query('//*[@data-nav-collapse]/@aria-expanded')->item(0)?->nodeValue);
        self::assertSame('Hide the menu', $open->query('//*[@data-nav-collapse]/@aria-label')->item(0)?->nodeValue);
        self::assertSame('main-nav', $open->query('//*[@data-nav-collapse]/@aria-controls')->item(0)?->nodeValue);

        $folded = $this->dom($this->browser($op, 'GET', '/tenants', cookies: [UiRoutes::NAV_COOKIE => 'collapsed']));
        self::assertSame(1, $folded->query('/html[@data-nav-collapsed]')->length);
        self::assertSame('false', $folded->query('//*[@data-nav-collapse]/@aria-expanded')->item(0)?->nodeValue);
        self::assertSame('Show the menu', $folded->query('//*[@data-nav-collapse]/@aria-label')->item(0)?->nodeValue);
        self::assertSame(1, $folded->query('//aside[@id="main-nav"]')->length, 'Folded is a style: the menu is still in the page for the phone sheet.');

        $other = $this->dom($this->browser($op, 'GET', '/tenants', cookies: [UiRoutes::NAV_COOKIE => '<script>']));
        self::assertSame(0, $other->query('/html[@data-nav-collapsed]')->length, 'Any other value is ignored.');
    }

    public function testAnEmptyListOffersTheNextStepForThePersonsRole(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));
        $keys = "/tenants/{$tenant->publicId}/api-keys";

        $x = $this->dom($this->browser($owner, 'GET', $keys));
        self::assertSame(['No API keys yet.'], $this->texts($x, '//*[@data-empty]/p'));
        self::assertSame("$keys/new", $x->query('//*[@data-empty]//a[@data-create]/@href')->item(0)?->nodeValue);

        $x = $this->dom($this->browser($viewer, 'GET', $keys));
        self::assertSame(['No API keys yet.'], $this->texts($x, '//*[@data-empty]/p'));
        self::assertSame(0, $x->query('//*[@data-empty]//a')->length, 'A viewer cannot create one, so nothing is offered.');

        $x = $this->dom($this->browser($owner, 'GET', $keys, query: ['q' => 'nothing-like-this']));
        self::assertSame(['Clear the search'], $this->texts($x, '//*[@data-empty]//a[@data-empty-action]'));
        self::assertSame($keys, $x->query('//*[@data-empty]//a[@data-empty-action]/@href')->item(0)?->nodeValue);

        $x = $this->dom($this->browser($owner, 'GET', $keys, query: ['state' => 'deleted']));
        self::assertSame(['No deleted API keys.'], $this->texts($x, '//*[@data-empty]/p'));
        self::assertSame(['Show the active ones'], $this->texts($x, '//*[@data-empty]//a[@data-empty-action]'));

        $x = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/mail-traces"));
        self::assertSame("/tenants/{$tenant->publicId}/mail-domains", $x->query('//*[@data-empty]//a[@data-empty-action]/@href')->item(0)?->nodeValue);

        $x = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/quarantine"));
        self::assertSame("/tenants/{$tenant->publicId}/spam", $x->query('//*[@data-empty]//a[@data-empty-action]/@href')->item(0)?->nodeValue);
    }

    public function testAStateBadgeCarriesItsDot(): void
    {
        $this->tenant('Acme');
        $x = $this->dom($this->browser($this->signIn($this->operator()), 'GET', '/tenants'));
        $class = (string) $x->query('//*[@data-badge="active"]/@class')->item(0)?->nodeValue;
        self::assertStringContainsString('badge-green', $class);
        self::assertStringContainsString('badge-dot', $class);
        self::assertSame('Active', trim((string) $x->query('//*[@data-badge="active"]')->item(0)?->textContent), 'The state is a word, not only a colour.');
    }

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        $out = [];
        foreach ($x->query($query) ?: [] as $node) {
            $out[] = trim((string) preg_replace('/\s+/', ' ', (string) $node->textContent));
        }
        return $out;
    }
}
