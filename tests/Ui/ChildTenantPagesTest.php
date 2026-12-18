<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Support\AppTestCase;

/**
 * The admin UI of child tenants (slice 12): a parent's owner sees its children under the Child tenants tab and
 * runs them through their lifecycle; a child's pages show the parent to the parent's people and to operators
 * only; a child's own people see nothing of the hierarchy; a viewer of the parent reads and does not change.
 */
final class ChildTenantPagesTest extends AppTestCase
{
    public function testAParentsOwnerRunsAChildThroughItsLifecycleInTheUi(): void
    {
        $parent = $this->tenant('Parent Co');
        $session = $this->signIn($this->member($parent, 'owner', 'owner@parent.example'));
        $base = "/tenants/{$parent->publicId}/children";

        $empty = $this->dom($this->browser($session, 'GET', $base));
        self::assertSame('Child tenants', trim((string) $empty->query('//*[@data-tenant-tabs]//a[@aria-current="page"]')->item(0)?->textContent));
        self::assertSame(1, $empty->query('//*[@data-empty]')->length);
        self::assertGreaterThanOrEqual(1, $empty->query("//a[@href='$base/new']")->length, 'The owner may create one.');

        $invalid = $this->browser($session, 'POST', $base, ['name' => '', 'status' => 'active', 'daily_messages' => '']);
        self::assertSame(422, $invalid->status);
        $saved = $this->browser($session, 'POST', $base, ['name' => 'Customer One', 'status' => 'active', 'daily_messages' => '250']);
        self::assertSame([303, $base], [$saved->status, $saved->headers['Location']], $saved->body);
        $child = $this->services->tenantService()->get($this->operatorActor(), (string) $this->db->value("SELECT public_id FROM tenants WHERE name = 'Customer One'"));
        self::assertSame([$parent->id, 250], [$child->parentTenantId, $child->dailyMessageLimit()]);

        $list = $this->browser($session, 'GET', $base);
        self::assertStringContainsString('Customer One', $list->body);
        self::assertStringContainsString("/tenants/{$child->publicId}/api-keys", $list->body, 'The name opens the child.');

        $edit = $this->dom($this->browser($session, 'GET', "$base/{$child->publicId}/edit"));
        self::assertSame('250', $edit->query('//input[@name="daily_messages"]/@value')->item(0)?->nodeValue);
        $suspended = $this->browser($session, 'POST', "$base/{$child->publicId}", ['_version' => '1', 'name' => 'Customer One', 'status' => 'suspended', 'daily_messages' => '100']);
        self::assertSame(303, $suspended->status, $suspended->body);
        self::assertSame('suspended', $this->db->value('SELECT status FROM tenants WHERE id = ?', [$child->id]));

        // The child's pages: the parent in the breadcrumb, the parent in the sidebar, no Child tenants tab of its own.
        $childPage = $this->dom($this->browser($session, 'GET', "/tenants/{$child->publicId}/api-keys"));
        self::assertStringContainsString('Parent Co', (string) $childPage->query('//*[@data-breadcrumb]')->item(0)?->textContent);
        self::assertSame(1, $childPage->query("//*[@data-breadcrumb]//a[@href='$base']")->length);
        self::assertSame(0, $childPage->query('//*[@data-tenant-tabs]//a[normalize-space()="Child tenants"]')->length);
        self::assertSame(0, $childPage->query("//nav[@aria-label='Main']//a[@href='/tenants/{$child->publicId}/api-keys']")->length, 'A child reached through its parent is not a sidebar entry of its own.');

        $deleteModal = $this->browser($session, 'GET', "$base/{$child->publicId}/delete");
        self::assertStringContainsString('Delete child tenant "Customer One"?', $deleteModal->body);
        self::assertSame(303, $this->browser($session, 'POST', "$base/{$child->publicId}/delete")->status);
        self::assertNotNull($this->db->value('SELECT deleted_at FROM tenants WHERE id = ?', [$child->id]));
        self::assertSame(404, $this->browser($session, 'GET', "/tenants/{$child->publicId}/api-keys")->status, 'A deleted child is out of reach.');
        self::assertStringContainsString('Customer One', $this->browser($session, 'GET', $base, query: ['state' => 'deleted'])->body);
        self::assertSame(303, $this->browser($session, 'POST', "$base/{$child->publicId}/restore")->status);
        self::assertNull($this->db->value('SELECT deleted_at FROM tenants WHERE id = ?', [$child->id]));
    }

    public function testAViewerOfTheParentReadsAndAChildsOwnPeopleSeeNoHierarchy(): void
    {
        $parent = $this->tenant('Parent Co');
        $child = $this->services->tenantService()->createChild($this->operatorActor(), $parent->publicId, ['name' => 'Customer One']);
        $base = "/tenants/{$parent->publicId}/children";

        $viewer = $this->signIn($this->member($parent, 'viewer', 'viewer@parent.example'));
        $page = $this->dom($this->browser($viewer, 'GET', $base));
        self::assertSame(0, $page->query("//a[@href='$base/new']")->length, 'A viewer does not create.');
        self::assertSame(403, $this->browser($viewer, 'POST', $base, ['name' => 'Nope', 'status' => 'active'])->status);

        $own = $this->signIn($this->member($child, 'owner', 'owner@customer-one.example'));
        $mine = $this->browser($own, 'GET', "/tenants/{$child->publicId}/api-keys");
        self::assertSame(200, $mine->status);
        foreach (['Parent Co', $parent->publicId, 'Child tenants'] as $hidden) {
            self::assertStringNotContainsString($hidden, $mine->body);
        }
        self::assertSame(404, $this->browser($own, 'GET', $base)->status);
    }

    public function testOperatorsSeeWhichTenantsAreChildrenAndTheirParent(): void
    {
        $parent = $this->tenant('Parent Co');
        $child = $this->services->tenantService()->createChild($this->operatorActor(), $parent->publicId, ['name' => 'Customer One']);
        $op = $this->operatorSession();
        $list = $this->browser($op, 'GET', '/tenants');
        self::assertStringContainsString('Child tenant', $list->body);
        $childPage = $this->dom($this->browser($op, 'GET', "/tenants/{$child->publicId}/api-keys"));
        $crumbs = (string) $childPage->query('//*[@data-breadcrumb]')->item(0)?->textContent;
        self::assertStringContainsString('Tenants', $crumbs);
        self::assertStringContainsString('Parent Co', $crumbs);
        $parentPage = $this->dom($this->browser($op, 'GET', "/tenants/{$parent->publicId}/children"));
        self::assertStringContainsString('Customer One', (string) $parentPage->document->saveHTML());
    }
}
