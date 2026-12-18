<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Db\ListQuery;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenancy\SendingDecision;
use Mailkern\Tenancy\SendingPolicy;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Child tenants (docs/PLAN.md slice 12) through TenantService: the whole lifecycle by a parent's key, the
 * one-level rule, the audit on both trails, and what deleting, suspending and erasing a parent does to its
 * children (section 5).
 */
final class ChildTenantServiceTest extends AppTestCase
{
    public function testAParentsKeyRunsAChildThroughTheWholeLifecycle(): void
    {
        $parent = $this->tenant('Parent Co');
        $secret = $this->key($parent, Scope::ALL, 'Parent key')['secret'];
        $service = $this->services->tenantService();
        $actor = fn () => $this->services->apiKeyAuthenticator()->authenticate($secret, '10.0.0.2');

        $child = $service->createChild($actor(), $parent->publicId, ['name' => 'Customer One', 'limits' => ['daily_messages' => 10]]);
        self::assertSame([$parent->id, $parent->publicId, 'active', 10], [$child->parentTenantId, $child->parentPublicId, $child->status, $child->dailyMessageLimit()]);
        self::assertTrue($child->isChild());
        self::assertSame([$child->publicId], array_map(static fn ($t) => $t->publicId, $service->listChildren($actor(), $parent->publicId, new ListQuery('active', 50))->items));

        $this->tick();
        $updated = $service->updateChild($actor(), $parent->publicId, $child->publicId, $child->version, ['name' => 'Customer One Ltd', 'status' => 'suspended']);
        self::assertSame(['Customer One Ltd', 'suspended', $child->version + 1], [$updated->name, $updated->status, $updated->version]);
        $this->assertRefused(fn () => $service->updateChild($actor(), $parent->publicId, $child->publicId, $child->version, ['name' => 'Stale']), 412, 'version_mismatch');

        $deleted = $service->deleteChild($actor(), $parent->publicId, $child->publicId);
        self::assertNotNull($deleted->deletedAt);
        self::assertSame([], $service->listChildren($actor(), $parent->publicId, new ListQuery('active', 50))->items);
        self::assertCount(1, $service->listChildren($actor(), $parent->publicId, new ListQuery('deleted', 50))->items);
        // While a child exists, deleted or not, the parent cannot be erased.
        $op = $this->operatorActor();
        $service->delete($op, $parent->publicId);
        $blocked = $service->previewHardDelete($op, $parent->publicId);
        self::assertSame(['tenant'], array_column($blocked['blocked_by'], 'type'));
        $service->restore($op, $parent->publicId);

        $restored = $service->restoreChild($actor(), $parent->publicId, $child->publicId);
        self::assertNull($restored->deletedAt);
        $service->deleteChild($actor(), $parent->publicId, $child->publicId);
        $preview = $service->previewChildHardDelete($actor(), $parent->publicId, $child->publicId);
        self::assertSame(['type' => 'tenant', 'id' => $child->publicId, 'name' => 'Customer One Ltd'], $preview['resource']);
        $service->hardDeleteChild($actor(), $parent->publicId, $child->publicId, (string) $preview['confirm_token']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenants WHERE public_id = ?', [$child->publicId]));

        // Both trails: the child's own (gone with it, but the platform keeps the erasure) and the parent's.
        $parentTrail = $this->db->rows('SELECT action FROM audit_events WHERE tenant_id = ? ORDER BY id', [$parent->id]);
        self::assertSame(['child_tenant.created', 'child_tenant.updated', 'child_tenant.deleted', 'child_tenant.restored', 'child_tenant.deleted', 'child_tenant.erased'], array_values(array_filter(array_column($parentTrail, 'action'), static fn (string $a): bool => str_starts_with($a, 'child_tenant.'))));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE tenant_id IS NULL AND action = 'tenant.erased' AND target_public_id = ?", [$child->publicId]));
        // Now the parent can be erased.
        $service->delete($op, $parent->publicId);
        self::assertSame([], $service->previewHardDelete($op, $parent->publicId)['blocked_by']);
    }

    public function testOneLevelOnlyAndScopesApply(): void
    {
        $parent = $this->tenant('Parent Co');
        $child = $this->services->tenantService()->createChild($this->operatorActor(), $parent->publicId, ['name' => 'Customer One']);
        $childKey = $this->key($child, Scope::ALL, 'Child key');
        $this->assertRefused(fn () => $this->services->tenantService()->createChild($childKey['actor'], $child->publicId, ['name' => 'Grandchild']), 403, 'cannot_have_children');
        $this->assertRefused(fn () => $this->services->tenantService()->createChild($this->operatorActor(), $child->publicId, ['name' => 'Grandchild']), 403, 'cannot_have_children');
        $reader = $this->key($parent, [Scope::TENANTS_READ], 'Reader');
        $this->assertRefused(fn () => $this->services->tenantService()->createChild($reader['actor'], $parent->publicId, ['name' => 'Nope']), 403, 'missing_scope');
        $writer = $this->key($parent, [Scope::TENANTS_READ, Scope::TENANTS_WRITE], 'Writer');
        $this->assertRefused(fn () => $this->services->tenantService()->deleteChild($writer['actor'], $parent->publicId, $child->publicId), 403, 'missing_scope');
        // A member of the parent: the owner manages children, a member reads them.
        $member = $this->actorFor($this->member($parent, 'member'));
        self::assertSame($child->publicId, $this->services->tenantService()->getChild($member, $parent->publicId, $child->publicId)->publicId);
        $this->assertRefused(fn () => $this->services->tenantService()->createChild($member, $parent->publicId, ['name' => 'Nope']), 403, 'missing_scope');
        $owner = $this->actorFor($this->member($parent, 'owner'));
        self::assertSame('Customer Two', $this->services->tenantService()->createChild($owner, $parent->publicId, ['name' => 'Customer Two'])->name);
    }

    public function testDeletingTheParentStopsItsChildrenAndRestoringItBringsThemBack(): void
    {
        $op = $this->operatorActor();
        $parent = $this->tenant('Parent Co');
        $service = $this->services->tenantService();
        $child = $service->createChild($op, $parent->publicId, ['name' => 'Customer One']);
        $childKey = $this->key($child, Scope::ALL, 'Child key');
        $childOwner = $this->member($child, 'owner', 'owner@customer-one.example');
        $parentOwner = $this->member($parent, 'owner', 'owner@parent.example');
        self::assertArrayHasKey($child->id, $this->actorFor($parentOwner)->tenants, 'The parent\'s owner reaches the child.');

        $service->delete($op, $parent->publicId);
        // The child's own record stays as it was, yet it is out of service: keys, people, sending.
        self::assertNull($service->get($op, $child->publicId)->deletedAt);
        self::assertTrue($service->get($op, $child->publicId)->isInactive());
        self::assertSame(401, $this->http('GET', '/v1/me', $childKey['secret'])->status);
        self::assertSame([], $this->actorFor($childOwner)->tenants);
        self::assertSame(SendingDecision::TENANT_DELETED, SendingPolicy::for($service->get($op, $child->publicId))->reason);
        $this->assertRefused(fn () => $service->restoreChild($op, $parent->publicId, $child->publicId), 409, 'not_deleted');

        $service->restore($op, $parent->publicId);
        self::assertSame(200, $this->http('GET', '/v1/me', $childKey['secret'])->status);
        self::assertArrayHasKey($child->id, $this->actorFor($childOwner)->tenants);
        self::assertTrue(SendingPolicy::for($service->get($op, $child->publicId))->allowed);

        // A child deleted on its own cannot come back while its parent is deleted.
        $service->deleteChild($op, $parent->publicId, $child->publicId);
        $service->delete($op, $parent->publicId);
        $this->assertRefused(fn () => $service->restore($op, $child->publicId), 409, 'parent_deleted');
    }

    public function testSuspendingTheParentHoldsItsChildrensSendingWithoutChangingThem(): void
    {
        $op = $this->operatorActor();
        $parent = $this->tenant('Parent Co');
        $service = $this->services->tenantService();
        $child = $service->createChild($op, $parent->publicId, ['name' => 'Customer One']);
        $service->update($op, $parent->publicId, $service->get($op, $parent->publicId)->version, ['status' => 'suspended']);

        $seen = $service->get($op, $child->publicId);
        self::assertSame('active', $seen->status, 'Its own status is unchanged.');
        $decision = SendingPolicy::for($seen);
        self::assertSame([false, SendingDecision::TENANT_SUSPENDED], [$decision->allowed, $decision->reason]);
        $childKey = $this->key($child, Scope::ALL, 'Child key');
        self::assertSame(200, $this->http('GET', '/v1/me', $childKey['secret'])->status, 'Its keys and people still work: read and manage, not send.');

        $service->update($op, $parent->publicId, $service->get($op, $parent->publicId)->version, ['status' => 'active']);
        self::assertTrue(SendingPolicy::for($service->get($op, $child->publicId))->allowed);
    }
}
