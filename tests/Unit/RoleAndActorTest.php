<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Role;
use Mailkern\Tenancy\Scope;
use PHPUnit\Framework\TestCase;

/** The roles' scopes and how an actor's reach and scopes follow from its memberships. */
final class RoleAndActorTest extends TestCase
{
    public function testRolesAreNestedAndOnlyTheOwnerDeletesOrManagesMembers(): void
    {
        self::assertSame(Scope::ALL, Role::scopes(Role::OWNER));
        self::assertSame([], array_diff(Role::scopes(Role::VIEWER), Role::scopes(Role::MEMBER)), 'A viewer holds less than a member.');
        self::assertSame([], array_diff(Role::scopes(Role::MEMBER), Role::scopes(Role::OWNER)), 'A member holds less than an owner.');
        foreach ([Role::MEMBER, Role::VIEWER] as $role) {
            self::assertSame([], array_values(array_intersect(Role::scopes($role), [Scope::API_KEYS_DELETE, Scope::MEMBERS_WRITE, Scope::MEMBERS_DELETE])), $role);
        }
        self::assertNotContains(Scope::API_KEYS_WRITE, Role::scopes(Role::VIEWER));
        // #873: members and viewers read the mail traces and the quarantine; releasing and deleting stay the owners'
        foreach ([Role::MEMBER, Role::VIEWER] as $role) {
            self::assertContains(Scope::MAIL_TRACES_READ, Role::scopes($role), $role);
            self::assertContains(Scope::QUARANTINE_READ, Role::scopes($role), $role);
            self::assertSame([], array_values(array_intersect(Role::scopes($role), [Scope::QUARANTINE_WRITE, Scope::QUARANTINE_DELETE, Scope::SPAM_WRITE])), $role);
        }
        self::assertSame([], Role::scopes('admin'));
        self::assertSame(array_keys(Role::LABELS), Role::ALL);
    }

    public function testAMemberReachesOnlyTheirTenantsWithTheirRolesScopes(): void
    {
        $actor = Actor::user(5, 'usr_X', 'pat@example.com', false, null, [
            10 => ['membership_id' => 'mem_A', 'public_id' => 'tnt_A', 'name' => 'A', 'role' => Role::OWNER],
            11 => ['membership_id' => 'mem_B', 'public_id' => 'tnt_B', 'name' => 'B', 'role' => Role::VIEWER],
        ]);
        self::assertTrue($actor->isMember());
        self::assertTrue($actor->reachesTenant(10));
        self::assertTrue($actor->reachesTenant(11));
        self::assertFalse($actor->reachesTenant(12));
        self::assertSame(Role::VIEWER, $actor->roleIn(11));
        self::assertNull($actor->roleIn(12));

        self::assertTrue($actor->hasScope(Scope::MEMBERS_DELETE, 10));
        self::assertFalse($actor->hasScope(Scope::API_KEYS_WRITE, 11));
        self::assertTrue($actor->hasScope(Scope::API_KEYS_READ, 11));
        self::assertFalse($actor->hasScope(Scope::API_KEYS_READ, 12));
        self::assertFalse($actor->hasScope(Scope::API_KEYS_READ), 'Without a tenant a member holds nothing.');

        self::assertTrue($actor->holdsRole(Role::OWNER, 10));
        self::assertTrue($actor->holdsRole(Role::VIEWER, 11));
        self::assertFalse($actor->holdsRole(Role::MEMBER, 11));
        self::assertFalse($actor->holdsRole(Role::VIEWER, 12));
    }

    public function testAPersonWithoutMembershipsReachesNoTenant(): void
    {
        $actor = Actor::user(5, 'usr_X', 'pat@example.com', false);
        self::assertFalse($actor->isMember());
        self::assertFalse($actor->reachesTenant(1));
        self::assertFalse($actor->hasScope(Scope::AUDIT_READ, 1));
    }

    public function testOperatorsReachEverythingAndKeysOnlyTheirOwnTenant(): void
    {
        $operator = Actor::user(1, 'usr_O', 'op@example.com', true);
        self::assertFalse($operator->isMember());
        self::assertTrue($operator->reachesTenant(99));
        self::assertTrue($operator->holdsRole(Role::OWNER, 99));

        $key = Actor::apiKey(3, 'key_K', 'Server', 10, 'tnt_A', [Scope::MEMBERS_READ, Scope::MEMBERS_WRITE]);
        self::assertTrue($key->hasScope(Scope::MEMBERS_WRITE, 10));
        self::assertTrue($key->hasScope(Scope::MEMBERS_WRITE));
        self::assertFalse($key->hasScope(Scope::MEMBERS_WRITE, 11));
        self::assertFalse($key->reachesTenant(11));
        self::assertFalse($key->holdsRole(Role::VIEWER, 10), 'A viewer also reads API keys and the audit log, which the key does not.');
    }

    public function testAMailboxSendsOnlyInItsOwnTenantAndDoesNothingElse(): void
    {
        $mailbox = Actor::mailbox(7, 'mbx_M', 'one@mail.example.com', 10, 'tnt_A');
        self::assertTrue($mailbox->isMailbox());
        self::assertTrue($mailbox->hasScope(Scope::SMTP_SEND, 10));
        self::assertFalse($mailbox->hasScope(Scope::SMTP_SEND, 11));
        self::assertFalse($mailbox->hasScope(Scope::MESSAGES_WRITE, 10));
        self::assertFalse($mailbox->hasScope(Scope::MESSAGES_READ, 10));
        self::assertTrue($mailbox->reachesTenant(10));
        self::assertFalse($mailbox->reachesTenant(11));
        self::assertFalse($mailbox->reachesAsParent(10));
        self::assertFalse($mailbox->holdsRole(Role::VIEWER, 10));
        self::assertSame(['mailbox', 'one@mail.example.com'], [$mailbox->recordType(), $mailbox->labelIn(10)]);
    }

    public function testAParentsKeyReachesItsChildrenWithItsOwnScopesAndNothingElse(): void
    {
        $key = Actor::apiKey(3, 'key_K', 'Parent', 10, 'tnt_P', [Scope::API_KEYS_READ, Scope::TENANTS_READ], null, [20, 21]);
        foreach ([10, 20, 21] as $tenant) {
            self::assertTrue($key->reachesTenant($tenant), "tenant $tenant");
            self::assertTrue($key->hasScope(Scope::API_KEYS_READ, $tenant), "tenant $tenant");
            self::assertFalse($key->hasScope(Scope::API_KEYS_WRITE, $tenant), "tenant $tenant: the key's own scopes, no more");
        }
        self::assertTrue($key->reachesAsParent(20));
        self::assertFalse($key->reachesAsParent(10), 'its own tenant is not its child');
        self::assertFalse($key->reachesTenant(22));
        self::assertFalse($key->hasScope(Scope::API_KEYS_READ, 22));

        // A child's key: its own tenant, never the parent.
        $child = Actor::apiKey(4, 'key_C', 'Child', 20, 'tnt_C', Scope::ALL);
        self::assertFalse($child->reachesTenant(10));
        self::assertFalse($child->reachesAsParent(10));
        self::assertFalse($child->hasScope(Scope::API_KEYS_READ, 21));

        // On a child's records the parent's key is not named; on its own tenant's it is.
        self::assertSame('Parent', $key->labelIn(10));
        self::assertSame('API key of the managing tenant', $key->labelIn(20));
        self::assertSame('Parent', $key->labelIn(null));
    }

    public function testAParentsPersonIsNotNamedOnAChildsRecords(): void
    {
        $person = Actor::user(5, 'usr_X', 'pat@parent.example', false, null, [
            10 => ['membership_id' => 'mem_A', 'public_id' => 'tnt_P', 'name' => 'Parent', 'role' => Role::OWNER, 'is_child' => false],
            20 => ['membership_id' => '', 'public_id' => 'tnt_C', 'name' => 'Child', 'role' => Role::OWNER, 'is_child' => true, 'via' => 'tnt_P'],
        ]);
        self::assertSame('pat@parent.example', $person->labelIn(10));
        self::assertSame('Member of the managing tenant', $person->labelIn(20));
        self::assertSame('Member of the managing tenant', $person->labelIn(0), 'a child being created');
        self::assertSame('op@example.com', Actor::user(1, 'usr_O', 'op@example.com', true)->labelIn(20), 'operators are named');
    }

    public function testMembersAndViewersReadChildTenantsAndOnlyOwnersManageThem(): void
    {
        self::assertContains(Scope::TENANTS_READ, Role::scopes(Role::VIEWER));
        self::assertContains(Scope::TENANTS_READ, Role::scopes(Role::MEMBER));
        self::assertNotContains(Scope::TENANTS_WRITE, Role::scopes(Role::MEMBER));
        self::assertNotContains(Scope::TENANTS_DELETE, Role::scopes(Role::MEMBER));
        self::assertContains(Scope::TENANTS_DELETE, Role::scopes(Role::OWNER));
    }
}
