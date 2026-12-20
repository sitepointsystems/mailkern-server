<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Db\ListQuery;
use Mailkern\Memberships\LastOwnerRule;
use Mailkern\Memberships\Membership;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Users\User;

/** Memberships: adding by e-mail, roles and their scopes, the escalation and last-owner rules, and the delete rules. */
final class MembershipServiceTest extends AppTestCase
{
    public function testAnOperatorAddsAnExistingUserByEmailAndTheAuditTrailRecordsIt(): void
    {
        $tenant = $this->tenant();
        $person = $this->plainUser('pat@example.com');
        $service = $this->services->membershipService();
        $membership = $service->create($this->operatorActor(), $tenant->publicId, ['email' => ' PAT@example.com ']);

        self::assertMatchesRegularExpression('/^mem_[0-9A-Z]{26}$/', $membership->publicId);
        self::assertSame([$person->id, 'pat@example.com', 'Pat Person', 'member', true], [$membership->userId, $membership->email, $membership->userName, $membership->role, $membership->userActive]);
        $event = $this->db->row("SELECT * FROM audit_events WHERE action = 'membership.created'");
        self::assertSame([$tenant->id, $membership->publicId], [(int) $event['tenant_id'], $event['target_public_id']]);
        self::assertSame(['user' => $person->publicId, 'role' => 'member'], json_decode((string) $event['detail'], true));
    }

    public function testAddingRefusesUnknownDeletedAndDuplicatePeopleAndDeletedTenants(): void
    {
        $tenant = $this->tenant();
        $op = $this->operatorActor();
        $service = $this->services->membershipService();
        $failure = $this->assertRefused(fn () => $service->create($op, $tenant->publicId, ['email' => 'nobody@example.com']), 422, 'validation_failed');
        self::assertSame(['/name', 'required'], [$failure->extra['errors'][0]['pointer'], $failure->extra['errors'][0]['code']], 'An unknown address needs a name for the new account.');

        // A deleted account counts as no account: a new one is made, the deleted one stays as it is.
        $gone = $this->plainUser('gone@example.com');
        $this->services->userService()->delete($op, $gone->publicId);
        $this->assertRefused(fn () => $service->create($op, $tenant->publicId, ['email' => 'gone@example.com']), 422, 'validation_failed');

        $person = $this->member($tenant);
        $failure = $this->assertRefused(fn () => $service->create($op, $tenant->publicId, ['email' => $person->email]), 422, 'validation_failed');
        self::assertSame(['/email', 'taken'], [$failure->extra['errors'][0]['pointer'], $failure->extra['errors'][0]['code']]);

        $this->services->tenantService()->delete($op, $tenant->publicId);
        $this->assertRefused(fn () => $service->create($op, $tenant->publicId, ['email' => $this->plainUser('late@example.com')->email]), 409, 'parent_deleted');
        $this->assertRefused(fn () => $service->create($op, 'tnt_00000000000000000000000000', ['email' => 'late@example.com']), 404, 'not_found');
    }

    public function testAMembersRoleDecidesWhatTheyMayDoInTheTenant(): void
    {
        $tenant = $this->tenant();
        $viewer = $this->actorFor($this->member($tenant, 'viewer'));
        $member = $this->actorFor($this->member($tenant, 'member'));
        $owner = $this->actorFor($this->member($tenant, 'owner'));
        $keys = $this->services->apiKeyService();
        $members = $this->services->membershipService();

        self::assertCount(3, $members->list($viewer, $tenant->publicId, new ListQuery())->items, 'Everyone reads the member list.');
        $keys->list($viewer, $tenant->publicId, new ListQuery());
        $this->assertRefused(fn () => $keys->create($viewer, $tenant->publicId, ['name' => 'Nope']), 403, 'missing_scope');

        $created = $keys->create($member, $tenant->publicId, ['name' => 'Server']);
        self::assertSame(Scope::DEFAULT, $created['key']->scopes);
        $this->assertRefused(fn () => $keys->create($member, $tenant->publicId, ['name' => 'Wide', 'scopes' => [Scope::API_KEYS_DELETE]]), 422, 'validation_failed');
        $this->assertRefused(fn () => $keys->delete($member, $tenant->publicId, $created['key']->publicId), 403, 'missing_scope');
        $this->assertRefused(fn () => $members->create($member, $tenant->publicId, ['email' => $this->plainUser('new@example.com')->email]), 403, 'missing_scope');

        $keys->delete($owner, $tenant->publicId, $created['key']->publicId);
        $wide = $keys->create($owner, $tenant->publicId, ['name' => 'Wide', 'scopes' => Scope::ALL]);
        self::assertSame(Scope::ALL, $wide['key']->scopes);
        $members->create($owner, $tenant->publicId, ['email' => 'new@example.com', 'role' => 'viewer']);
    }

    public function testNobodyGrantsOrManagesARoleTheyDoNotHold(): void
    {
        $tenant = $this->tenant();
        $this->member($tenant, 'owner');
        $limited = $this->key($tenant, [Scope::MEMBERS_READ, Scope::MEMBERS_WRITE, Scope::MEMBERS_DELETE, Scope::API_KEYS_READ, Scope::AUDIT_READ, Scope::SES_CONNECTIONS_READ, Scope::DOMAINS_READ, Scope::SUPPRESSIONS_READ, Scope::MESSAGES_READ, Scope::WEBHOOKS_READ, Scope::USAGE_READ, Scope::TENANTS_READ, Scope::MAIL_DOMAINS_READ, Scope::MAILBOXES_READ, Scope::SPAM_READ, Scope::MAIL_TRACES_READ, Scope::QUARANTINE_READ]);
        $service = $this->services->membershipService();

        $viewer = $service->create($limited['actor'], $tenant->publicId, ['email' => $this->plainUser('v@example.com')->email, 'role' => 'viewer']);
        self::assertSame('viewer', $viewer->role);
        $this->assertRefused(fn () => $service->create($limited['actor'], $tenant->publicId, ['email' => $this->plainUser('m@example.com')->email, 'role' => 'member']), 403, 'role_escalation');
        $this->assertRefused(fn () => $service->update($limited['actor'], $tenant->publicId, $viewer->publicId, 1, ['role' => 'owner']), 403, 'role_escalation');

        $owner2 = $this->membershipOf($this->member($tenant, 'owner'), $tenant->id);
        $this->assertRefused(fn () => $service->update($limited['actor'], $tenant->publicId, $owner2->publicId, 1, ['role' => 'viewer']), 403, 'role_escalation');
        $this->assertRefused(fn () => $service->delete($limited['actor'], $tenant->publicId, $owner2->publicId), 403, 'role_escalation');
        $service->delete($limited['actor'], $tenant->publicId, $viewer->publicId);
        self::assertSame('owner', $this->membershipOf($this->users($owner2), $tenant->id)->role, 'The refused calls changed nothing.');
    }

    public function testTheLastOwnerCanBeNeitherRemovedNorDemoted(): void
    {
        $tenant = $this->tenant();
        $op = $this->operatorActor();
        $service = $this->services->membershipService();
        $first = $this->membershipOf($this->member($tenant, 'owner'), $tenant->id);

        $this->assertRefused(fn () => $service->update($op, $tenant->publicId, $first->publicId, 1, ['role' => 'member']), 409, 'last_owner');
        $this->assertRefused(fn () => $service->delete($op, $tenant->publicId, $first->publicId), 409, 'last_owner');
        $service->update($op, $tenant->publicId, $first->publicId, 1, ['role' => 'owner']);

        $secondUser = $this->member($tenant, 'owner');
        $this->services->userService()->delete($op, $secondUser->publicId);
        $this->assertRefused(fn () => $service->delete($op, $tenant->publicId, $first->publicId), 409, 'last_owner'); // An owner whose account is deleted does not count.

        $third = $this->membershipOf($this->member($tenant, 'owner'), $tenant->id);
        $demoted = $service->update($this->actorFor($this->users($first)), $tenant->publicId, $first->publicId, 2, ['role' => 'viewer']);
        self::assertSame(['viewer', 3], [$demoted->role, $demoted->version]);
        $this->assertRefused(fn () => $service->delete($op, $tenant->publicId, $third->publicId), 409, 'last_owner');
    }

    /**
     * Work item #707 (QA report 5): the rule holds on every path, with one refusal: removing the membership,
     * changing its role, deleting the owner's account, and again after a restore, in any order.
     */
    public function testATenantNeverLosesItsLastOwnerOnAnyPathAndTheAnswerIsTheSame(): void
    {
        $tenant = $this->tenant();
        $op = $this->operatorActor();
        $service = $this->services->membershipService();
        $ownerUser = $this->member($tenant, 'owner');
        $owner = $this->membershipOf($ownerUser, $tenant->id);
        $this->member($tenant, 'viewer');

        $messages = [];
        $messages[] = $this->assertRefused(fn () => $service->delete($op, $tenant->publicId, $owner->publicId), 409, 'last_owner')->detail;
        $messages[] = $this->assertRefused(fn () => $service->update($op, $tenant->publicId, $owner->publicId, 1, ['role' => 'viewer']), 409, 'last_owner')->detail;
        $messages[] = $this->assertRefused(fn () => $this->services->userService()->delete($op, $ownerUser->publicId), 409, 'last_owner')->detail;
        self::assertNull($this->db->value('SELECT deleted_at FROM users WHERE id = ?', [$ownerUser->id]), 'The account was not deleted.');

        // A second owner comes and goes; the answer for the first is the same each time.
        $second = $this->membershipOf($this->member($tenant, 'owner'), $tenant->id);
        $service->delete($op, $tenant->publicId, $second->publicId);
        $messages[] = $this->assertRefused(fn () => $service->delete($op, $tenant->publicId, $owner->publicId), 409, 'last_owner')->detail;
        $service->restore($op, $tenant->publicId, $second->publicId);
        $service->delete($op, $tenant->publicId, $owner->publicId);
        $messages[] = $this->assertRefused(fn () => $service->delete($op, $tenant->publicId, $second->publicId), 409, 'last_owner')->detail;
        $service->restore($op, $tenant->publicId, $owner->publicId);
        $service->delete($op, $tenant->publicId, $second->publicId);
        $messages[] = $this->assertRefused(fn () => $service->delete($op, $tenant->publicId, $owner->publicId), 409, 'last_owner')->detail;

        self::assertSame([LastOwnerRule::MESSAGE], array_values(array_unique($messages)));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM memberships m JOIN users u ON u.id = m.user_id WHERE m.tenant_id = ? AND m.role = 'owner' AND m.deleted_at IS NULL AND u.deleted_at IS NULL", [$tenant->id]));

        // With another owner, the account can go.
        $this->member($tenant, 'owner');
        $this->services->userService()->delete($op, $ownerUser->publicId);
        self::assertNotNull($this->db->value('SELECT deleted_at FROM users WHERE id = ?', [$ownerUser->id]));
    }

    public function testUpdateNeedsTheVersionAndRefusesDeletedMemberships(): void
    {
        $tenant = $this->tenant();
        $op = $this->operatorActor();
        $service = $this->services->membershipService();
        $this->member($tenant, 'owner');
        $m = $this->membershipOf($this->member($tenant), $tenant->id);

        $this->assertRefused(fn () => $service->update($op, $tenant->publicId, $m->publicId, null, ['role' => 'viewer']), 428, 'version_required');
        $this->assertRefused(fn () => $service->update($op, $tenant->publicId, $m->publicId, 7, ['role' => 'viewer']), 412, 'version_mismatch');
        $service->delete($op, $tenant->publicId, $m->publicId);
        $this->assertRefused(fn () => $service->update($op, $tenant->publicId, $m->publicId, 1, ['role' => 'viewer']), 409, 'deleted');
    }

    public function testRemovingAMemberEndsTheirAccessAtOnceAndRestoringGivesItBack(): void
    {
        $tenant = $this->tenant();
        $op = $this->operatorActor();
        $service = $this->services->membershipService();
        $this->member($tenant, 'owner');
        $person = $this->member($tenant, 'viewer');
        $m = $this->membershipOf($person, $tenant->id);

        $removed = $service->delete($op, $tenant->publicId, $m->publicId);
        self::assertNotNull($removed->deletedAt);
        self::assertSame($removed->deletedAt, $service->delete($op, $tenant->publicId, $m->publicId)->deletedAt, 'Deleting twice changes nothing.');
        $this->assertRefused(fn () => $service->list($this->actorFor($person), $tenant->publicId, new ListQuery()), 404, 'not_found');
        self::assertSame([$m->publicId], array_map(static fn (Membership $x): string => $x->publicId, $service->list($op, $tenant->publicId, new ListQuery(state: 'deleted'))->items));

        $restored = $service->restore($op, $tenant->publicId, $m->publicId);
        self::assertNull($restored->deletedAt);
        $this->assertRefused(fn () => $service->restore($op, $tenant->publicId, $m->publicId), 409, 'not_deleted');
        self::assertCount(2, $service->list($this->actorFor($person), $tenant->publicId, new ListQuery())->items);
        self::assertSame(['membership.created', 'membership.deleted', 'membership.restored'], $this->db->column("SELECT action FROM audit_events WHERE target_public_id = ? ORDER BY id", [$m->publicId]));
    }

    public function testRestoreIsRefusedWhileAnotherMembershipIsLiveOrTheTenantOrPersonIsDeleted(): void
    {
        $tenant = $this->tenant();
        $op = $this->operatorActor();
        $service = $this->services->membershipService();
        $this->member($tenant, 'owner');
        $person = $this->member($tenant, 'viewer');
        $old = $this->membershipOf($person, $tenant->id);
        $service->delete($op, $tenant->publicId, $old->publicId);
        $new = $service->create($op, $tenant->publicId, ['email' => $person->email, 'role' => 'member']);
        $this->assertRefused(fn () => $service->restore($op, $tenant->publicId, $old->publicId), 409, 'restore_conflict');

        $service->delete($op, $tenant->publicId, $new->publicId);
        $this->services->userService()->delete($op, $person->publicId);
        $this->assertRefused(fn () => $service->restore($op, $tenant->publicId, $old->publicId), 409, 'parent_deleted');
        $this->services->userService()->restore($op, $person->publicId);

        $this->services->tenantService()->delete($op, $tenant->publicId);
        $this->assertRefused(fn () => $service->restore($op, $tenant->publicId, $old->publicId), 409, 'parent_deleted');
        $this->services->tenantService()->restore($op, $tenant->publicId);
        self::assertNull($service->restore($op, $tenant->publicId, $old->publicId)->deletedAt);
    }

    public function testADeletedOrSuspendedTenantAndItsMembers(): void
    {
        $tenant = $this->tenant();
        $op = $this->operatorActor();
        $person = $this->member($tenant, 'owner');
        self::assertArrayHasKey($tenant->id, $this->actorFor($person)->tenants);

        $this->services->tenantService()->update($op, $tenant->publicId, 1, ['status' => 'suspended']);
        self::assertArrayHasKey($tenant->id, $this->actorFor($person)->tenants, 'Members of a suspended tenant still sign in and manage it; it only stops sending.');

        $this->services->tenantService()->delete($op, $tenant->publicId);
        $actor = $this->actorFor($person);
        self::assertSame([], $actor->tenants, 'A deleted tenant is out of reach for its members.');
        $this->assertRefused(fn () => $this->services->membershipService()->list($actor, $tenant->publicId, new ListQuery()), 404, 'not_found');
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM memberships WHERE tenant_id = ? AND deleted_at IS NULL', [$tenant->id]), 'The memberships stay as they were.');

        $this->services->tenantService()->restore($op, $tenant->publicId);
        self::assertCount(1, $this->services->membershipService()->list($this->actorFor($person), $tenant->publicId, new ListQuery())->items, 'Restoring the tenant lets its members back in.');
    }

    public function testPermanentDeleteErasesOnlyTheMembershipWithAPreviewAndToken(): void
    {
        $tenant = $this->tenant();
        $op = $this->operatorActor();
        $service = $this->services->membershipService();
        $this->member($tenant, 'owner');
        $person = $this->member($tenant);
        $m = $this->membershipOf($person, $tenant->id);

        $this->assertRefused(fn () => $service->previewHardDelete($op, $tenant->publicId, $m->publicId), 409, 'not_deleted');
        $service->delete($op, $tenant->publicId, $m->publicId);
        $preview = $service->previewHardDelete($op, $tenant->publicId, $m->publicId);
        self::assertSame(['type' => 'membership', 'id' => $m->publicId, 'name' => $person->email], $preview['resource']);
        self::assertSame([[], [], []], [$preview['will_delete'], $preview['will_detach'], $preview['blocked_by']]);

        $this->assertRefused(fn () => $service->hardDelete($op, $tenant->publicId, $m->publicId, null), 428, 'confirmation_required');
        $service->hardDelete($op, $tenant->publicId, $m->publicId, $preview['confirm_token']);
        self::assertNull($this->db->value('SELECT id FROM memberships WHERE id = ?', [$m->id]));
        self::assertNotNull($this->db->value('SELECT id FROM users WHERE id = ? AND deleted_at IS NULL', [$person->id]), 'The person keeps their account.');
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'membership.erased' AND tenant_id = ?", [$tenant->id]));
        $this->assertRefused(fn () => $service->get($op, $tenant->publicId, $m->publicId), 404, 'not_found');
    }

    public function testErasingAUserOrATenantErasesTheirMemberships(): void
    {
        $op = $this->operatorActor();
        $a = $this->tenant('A');
        $b = $this->tenant('B');
        $person = $this->member($a);
        $this->services->membershipService()->create($op, $b->publicId, ['email' => $person->email]);
        $other = $this->member($b);

        $users = $this->services->userService();
        $users->delete($op, $person->publicId);
        $preview = $users->previewHardDelete($op, $person->publicId);
        self::assertSame(2, array_column($preview['will_delete'], 'count', 'type')['membership']);
        $users->hardDelete($op, $person->publicId, $preview['confirm_token']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM memberships WHERE user_id = ?', [$person->id]));

        $tenants = $this->services->tenantService();
        $tenants->delete($op, $b->publicId);
        $tenants->hardDelete($op, $b->publicId, $tenants->previewHardDelete($op, $b->publicId)['confirm_token']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM memberships WHERE tenant_id = ?', [$b->id]));
        self::assertNotNull($this->db->value('SELECT id FROM users WHERE id = ?', [$other->id]), 'The other member keeps their account.');
    }

    public function testSearchFindsMembersByEmailNameOrRole(): void
    {
        $tenant = $this->tenant();
        $op = $this->operatorActor();
        $this->member($tenant, 'owner', 'alice@example.com');
        $this->tick();
        $this->member($tenant, 'viewer', 'bob@example.com');
        $service = $this->services->membershipService();
        self::assertSame(['bob@example.com'], array_map(static fn (Membership $m): string => $m->email, $service->list($op, $tenant->publicId, new ListQuery(search: 'bob'))->items));
        self::assertSame(['alice@example.com'], array_map(static fn (Membership $m): string => $m->email, $service->list($op, $tenant->publicId, new ListQuery(search: 'owner'))->items));
        self::assertSame(['bob@example.com', 'alice@example.com'], array_map(static fn (Membership $m): string => $m->email, $service->list($op, $tenant->publicId, new ListQuery())->items), 'Newest first.');
    }

    private function membershipOf(User $user, int $tenantId): Membership
    {
        $publicId = (string) $this->db->value('SELECT public_id FROM memberships WHERE user_id = ? AND tenant_id = ? ORDER BY id DESC LIMIT 1', [$user->id, $tenantId]);
        return $this->services->membershipRepository()->find($publicId, $tenantId) ?? throw new \LogicException('No membership.');
    }

    private function users(Membership $m): User
    {
        return $this->services->userRepository()->byId($m->userId) ?? throw new \LogicException('No user.');
    }
}
