<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Http\Response;
use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\AppTestCase;
use PHPUnit\Framework\AssertionFailedError;

/**
 * Row menus never sit inside a box with an overflow rule (the owner's bug: a short table's card clipped
 * the open menu and grew scrollbars). Every list page with a row menu renders its menus in #kebab-layer at
 * the end of <body>; the check runs on every page a UI test renders (AppTestCase::browser), and here on
 * each list page with 1, 3 and 20 rows. The real-browser proof is tests/Browser (docs/PROGRESS.md).
 */
final class RowMenuLayerTest extends AppTestCase
{
    public function testEveryListPageKeepsItsRowMenusOutTheTableAtOneThreeAndTwentyRows(): void
    {
        $operator = $this->operator();
        $session = $this->signIn($operator);
        $tenant = $this->tenant('Acme');
        $made = 1;
        foreach ([1, 3, 20] as $rows) {
            for (; $made < $rows; $made++) {
                $this->tenant("Tenant $made");
                $this->plainUser("person$made@example.com");
                $this->key($tenant, name: "Key $made");
                $this->member($tenant, 'viewer', "member$made@example.com");
                $this->signIn($operator);
            }
            if ($made === 1) {
                $this->key($tenant, name: 'Key 0');
                $this->member($tenant, 'owner', 'member0@example.com');
            }
            $pages = ['/tenants', '/users', "/tenants/{$tenant->publicId}/api-keys", "/tenants/{$tenant->publicId}/members", '/profile/sessions', "/users/{$operator->publicId}/sessions"];
            foreach ($pages as $path) {
                $page = $this->browser($session, 'GET', $path);
                self::assertSame(200, $page->status, $path);
                $x = $this->dom($page);
                $buttons = $x->query('//tr[@data-row]//*[@data-kebab-toggle]')->length;
                self::assertGreaterThanOrEqual(min($rows, 20), $buttons, "$path with $rows rows has a menu per row.");
                self::assertSame($buttons, $x->query('//*[@id="kebab-layer"]/*[@data-kebab-menu]')->length, "$path: one menu in the layer per row button.");
                self::assertSame(0, $x->query('//table//*[@data-kebab-menu] | //*[contains(@class, "card")]//*[@data-kebab-menu]')->length, $path);
            }
        }
    }

    public function testTheDeletedTabAndTheAuditLogFollowTheSameRule(): void
    {
        $session = $this->operatorSession();
        $tenant = $this->tenant('Gone');
        $this->services->tenantService()->delete(Actor::system(), $tenant->publicId);
        $deleted = $this->dom($this->browser($session, 'GET', '/tenants', query: ['state' => 'deleted']));
        self::assertSame(1, $deleted->query('//*[@id="kebab-layer"]/*[@data-kebab-menu]')->length);

        $audit = $this->dom($this->browser($session, 'GET', '/audit'));
        self::assertSame(0, $audit->query('//*[@data-kebab-toggle]')->length, 'The audit log is read-only: no row menu at all.');
    }

    public function testTheCheckFailsAMenuPlacedInsideAnOverflowBox(): void
    {
        $inside = new Response(200, '<!doctype html><html><body><div class="card overflow-x-auto"><table><tr data-row="x"><td>'
            . '<div class="kebab" data-kebab><button data-kebab-toggle id="kb-x" aria-controls="km-x"></button></div>'
            . '<div class="kebab-menu" id="km-x" data-kebab-menu><a role="menuitem" href="/x">Edit</a></div>'
            . '</td></tr></table></div><div id="kebab-layer"></div></body></html>', []);
        try {
            $this->assertRowMenusOutsideOverflow($inside, 'a planted bad page');
        } catch (AssertionFailedError $e) {
            self::assertStringContainsString('inside an element with an overflow rule', $e->getMessage());
            return;
        }
        self::fail('A row menu inside an overflow box must fail the build.');
    }
}
