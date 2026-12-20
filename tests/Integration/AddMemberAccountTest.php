<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Auth\InitialPassword;
use Mailkern\Auth\SetPasswordLinks;
use Mailkern\Kernel\Logger;
use Mailkern\Memberships\Membership;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Users\User;

/**
 * "Add member" with an unknown e-mail address creates the account (docs/PLAN.md, R2a and decision 13):
 * account, initial password and membership in one transaction; the password shown once and never stored
 * or audited in clear; a forced change at the first sign-in, after which the initial password is dead;
 * "New initial password" only while the person has not chosen their own; and the set-password links
 * handed out before keep working until used or replaced.
 */
final class AddMemberAccountTest extends AppTestCase
{
    public function testAnUnknownAddressCreatesAPlainAccountWithAnInitialPasswordAndTheMembershipInOneGo(): void
    {
        $tenant = $this->tenant();
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));

        $added = $this->services->membershipService()->add($owner, $tenant->publicId, ['email' => ' New@Example.com ', 'name' => 'Nia New', 'role' => 'viewer']);

        $user = $this->services->userRepository()->liveByEmail('new@example.com');
        self::assertNotNull($user);
        self::assertSame(['Nia New', false, true, true, null], [$user->name, $user->operator, $user->hasPassword(), $user->mustChangePassword, $user->lastSignInAt]);
        self::assertSame([$user->id, 'viewer', true], [$added->membership->userId, $added->membership->role, $added->membership->userInvited]);
        self::assertNotNull($added->initialPassword);
        self::assertMatchesRegularExpression(InitialPassword::PATTERN, $added->initialPassword);
        self::assertSame($added->initialPassword, $added->toApi($tenant->publicId)['initial_password']);

        // Only an Argon2id hash is stored; no link is made any more.
        $hash = (string) $this->db->value('SELECT password_hash FROM users WHERE id = ?', [$user->id]);
        self::assertStringStartsWith('$argon2id$', $hash);
        self::assertTrue(password_verify($added->initialPassword, $hash));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM password_tokens'));

        $events = $this->db->rows("SELECT action, actor_label, tenant_id, target_public_id, detail FROM audit_events WHERE action IN ('user.created', 'membership.created') ORDER BY id DESC LIMIT 2");
        self::assertSame(['membership.created', 'user.created'], array_column($events, 'action'));
        self::assertSame(['owner@example.com', 'owner@example.com'], array_column($events, 'actor_label'));
        self::assertSame($user->publicId, $events[1]['target_public_id']);
        self::assertSame($tenant->id, (int) $events[1]['tenant_id']);
        self::assertTrue(json_decode((string) $events[1]['detail'], true)['initial_password_issued'], 'the audit event says a password was issued');
    }

    public function testTheInitialPasswordIsNeverInTheAuditTrailOrTheLog(): void
    {
        $log = fopen('php://memory', 'w+b');
        self::assertIsResource($log);
        $this->services->useLogger(new Logger('debug', $log));
        $tenant = $this->tenant();
        $admin = $this->key($tenant, Scope::ALL, 'Admin key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/members";
        $added = $this->http('POST', $base, $admin, ['email' => 'nia@example.com', 'name' => 'Nia New']);
        $again = $this->http('POST', "$base/{$added->data()['id']}/initial-password", $admin);
        self::assertSame([201, 200], [$added->status, $again->status]);

        rewind($log);
        $logged = (string) stream_get_contents($log);
        $trail = implode("\n", array_map(static fn (array $row): string => implode(' ', array_map('strval', $row)), $this->db->rows('SELECT * FROM audit_events')));
        foreach ([(string) $added->data()['initial_password'], (string) $again->data()['initial_password']] as $password) {
            self::assertMatchesRegularExpression(InitialPassword::PATTERN, $password);
            self::assertStringNotContainsString($password, $trail);
            self::assertStringNotContainsString($password, $logged);
            self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM users WHERE password_hash = ? OR name = ? OR email = ?', [$password, $password, $password]));
        }
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'membership.initial_password_issued'"));
        // Reading the member afterwards never shows it again.
        self::assertArrayNotHasKey('initial_password', $this->http('GET', "$base/{$added->data()['id']}", $admin)->data());
    }

    public function testIfTheMembershipCannotBeStoredNeitherTheAccountNorItsPasswordIsKept(): void
    {
        $tenant = $this->tenant();
        $op = $this->operatorActor();
        $before = (int) $this->db->value('SELECT COUNT(*) FROM audit_events');
        // The second step fails in the database itself, after the account and its password hash were written.
        $this->db->execute("CREATE TRIGGER fail_membership_insert BEFORE INSERT ON memberships FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'membership refused by test'");
        try {
            try {
                $this->services->membershipService()->add($op, $tenant->publicId, ['email' => 'rollback@example.com', 'name' => 'Rolled Back']);
                self::fail('The membership insert should have failed.');
            } catch (\PDOException $e) {
                self::assertStringContainsString('membership refused by test', $e->getMessage());
            }
        } finally {
            $this->db->execute('DROP TRIGGER IF EXISTS fail_membership_insert');
        }
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM users WHERE email = 'rollback@example.com'"));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM memberships WHERE tenant_id = ?', [$tenant->id]));
        self::assertSame($before, (int) $this->db->value('SELECT COUNT(*) FROM audit_events'), 'no audit event of a step that was rolled back');
        $this->assertRefused(fn () => $this->services->sessionAuth()->signIn('rollback@example.com', 'anything at all', '10.0.0.9', 'test'), 422, 'validation_failed');
    }

    public function testAKnownAccountIsOnlyAttachedWithoutAPasswordAndKeepsItsName(): void
    {
        $tenant = $this->tenant();
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $pat = $this->plainUser('pat@example.com');
        $hashBefore = (string) $this->db->value('SELECT password_hash FROM users WHERE id = ?', [$pat->id]);

        $added = $this->services->membershipService()->add($owner, $tenant->publicId, ['email' => 'pat@example.com', 'name' => 'Somebody Else']);

        self::assertNull($added->initialPassword);
        self::assertArrayNotHasKey('initial_password', $added->toApi($tenant->publicId));
        self::assertFalse($added->membership->userInvited);
        self::assertSame($pat->id, $added->membership->userId);
        $after = $this->services->userRepository()->liveByEmail('pat@example.com');
        self::assertSame(['Pat Person', $hashBefore, false], [$after?->name, $after?->passwordHash, $after?->mustChangePassword], 'an owner never changes an existing account');
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'user.created' AND actor_label = 'owner@example.com'"));
    }

    public function testNobodyCreatesAnOperatorThisWay(): void
    {
        $tenant = $this->tenant();
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $this->assertRefused(fn () => $this->services->membershipService()->add($owner, $tenant->publicId, ['email' => 'boss@example.com', 'name' => 'Boss', 'is_operator' => true]), 422, 'validation_failed');
        self::assertNull($this->services->userRepository()->liveByEmail('boss@example.com'));

        // Even an operator adding a member makes a plain account.
        $this->services->membershipService()->add($this->operatorActor(), $tenant->publicId, ['email' => 'plain@example.com', 'name' => 'Plain']);
        self::assertFalse($this->services->userRepository()->liveByEmail('plain@example.com')?->operator);
    }

    public function testAnApiKeyWithMembersWriteMayCreateAccountsButNotBeyondItsRole(): void
    {
        $tenant = $this->tenant();
        $key = $this->key($tenant, [Scope::API_KEYS_READ, Scope::AUDIT_READ, Scope::MEMBERS_READ, Scope::MEMBERS_WRITE, Scope::SES_CONNECTIONS_READ, Scope::DOMAINS_READ, Scope::SUPPRESSIONS_READ, Scope::MESSAGES_READ, Scope::WEBHOOKS_READ, Scope::USAGE_READ, Scope::TENANTS_READ, Scope::MAIL_DOMAINS_READ, Scope::MAILBOXES_READ, Scope::SPAM_READ, Scope::MAIL_TRACES_READ, Scope::QUARANTINE_READ]);
        $added = $this->services->membershipService()->add($key['actor'], $tenant->publicId, ['email' => 'viewer@example.com', 'name' => 'Vee', 'role' => 'viewer']);
        self::assertNotNull($added->initialPassword);
        $this->assertRefused(fn () => $this->services->membershipService()->add($key['actor'], $tenant->publicId, ['email' => 'owner2@example.com', 'name' => 'Oh', 'role' => 'owner']), 403, 'role_escalation');
        self::assertNull($this->services->userRepository()->liveByEmail('owner2@example.com'));
    }

    public function testTheFirstSignInLeadsOnlyToChoosingAPasswordAfterWhichTheInitialOneIsDead(): void
    {
        $tenant = $this->tenant();
        $added = $this->services->membershipService()->add($this->operatorActor(), $tenant->publicId, ['email' => 'nia@example.com', 'name' => 'Nia New']);
        $initial = (string) $added->initialPassword;
        $auth = $this->services->sessionAuth();

        // The initial password signs in, into a session that is held on "Choose your password".
        $first = $auth->signIn('nia@example.com', $initial, '10.0.0.9', 'first');
        self::assertTrue($first['user']->mustChangePassword);
        $other = $auth->signIn('nia@example.com', $initial, '10.0.0.9', 'second');
        $nia = $auth->actorFor($first['user']);

        // Its own password: the usual rules, and not the initial one.
        $users = $this->services->userService();
        self::assertSame(['/password', 'min_length'], $this->refusal(fn () => $users->choosePassword($nia, ['password' => 'short'], $first['session']->id)));
        self::assertSame(['/password', 'weak'], $this->refusal(fn () => $users->choosePassword($nia, ['password' => 'nia@example.com'], $first['session']->id)));
        self::assertSame(['/password', 'same'], $this->refusal(fn () => $users->choosePassword($nia, ['password' => $initial], $first['session']->id)));
        self::assertTrue($this->services->userRepository()->liveByEmail('nia@example.com')?->mustChangePassword, 'a refused choice changes nothing');

        $done = $users->choosePassword($nia, ['password' => 'a fine new password'], $first['session']->id);
        self::assertFalse($done->mustChangePassword);
        self::assertNotNull($auth->resolve($first['token']), 'the session that chose stays signed in');
        self::assertNull($auth->resolve($other['token']), 'other sessions are signed out, as at a password change');
        self::assertNotNull($auth->signIn('nia@example.com', 'a fine new password', '10.0.0.9', 'test')['token']);
        $this->assertRefused(fn () => $auth->signIn('nia@example.com', $initial, '10.0.0.9', 'test'), 422, 'validation_failed');
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'user.password_set' AND actor_label = 'nia@example.com'"));
        self::assertFalse($this->services->membershipService()->get($this->operatorActor(), $tenant->publicId, $added->membership->publicId)->userInvited);

        // Once chosen, there is nothing more to choose here: a change goes through the profile, with the current password.
        $this->assertRefused(fn () => $users->choosePassword($nia, ['password' => 'yet another password'], $first['session']->id), 409, 'not_required');
    }

    public function testChangingThePasswordOnTheProfileClearsTheFlagToo(): void
    {
        $tenant = $this->tenant();
        $added = $this->services->membershipService()->add($this->operatorActor(), $tenant->publicId, ['email' => 'nia@example.com', 'name' => 'Nia New']);
        $signedIn = $this->services->sessionAuth()->signIn('nia@example.com', (string) $added->initialPassword, '10.0.0.9', 'test');
        $nia = $this->services->sessionAuth()->actorFor($signedIn['user']);
        $this->services->userService()->updateProfile($nia, ['password' => 'a fine new password', 'current_password' => (string) $added->initialPassword], $signedIn['session']->id);
        self::assertFalse($this->services->userRepository()->liveByEmail('nia@example.com')?->mustChangePassword);
        $this->assertRefused(fn () => $this->services->sessionAuth()->signIn('nia@example.com', (string) $added->initialPassword, '10.0.0.9', 'test'), 422, 'validation_failed');
    }

    public function testFailedSignInsWithAnInitialPasswordAreLimitedAsEver(): void
    {
        $tenant = $this->tenant();
        $added = $this->services->membershipService()->add($this->operatorActor(), $tenant->publicId, ['email' => 'nia@example.com', 'name' => 'Nia New']);
        $auth = $this->services->sessionAuth();
        for ($i = 0; $i < 10; $i++) {
            $this->assertRefused(fn () => $auth->signIn('nia@example.com', 'AAAA-BBBB-CCCC-DDDD-EEEE', '10.0.0.' . $i, 'test'), 422, 'validation_failed');
        }
        $this->assertRefused(fn () => $auth->signIn('nia@example.com', (string) $added->initialPassword, '10.0.0.99', 'test'), 429, 'too_many_requests');
    }

    public function testANewInitialPasswordReplacesTheEarlierOne(): void
    {
        $tenant = $this->tenant();
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $service = $this->services->membershipService();
        $added = $service->add($owner, $tenant->publicId, ['email' => 'nia@example.com', 'name' => 'Nia New']);
        $again = $service->newInitialPassword($owner, $tenant->publicId, $added->membership->publicId);

        self::assertNotNull($again->initialPassword);
        self::assertNotSame($added->initialPassword, $again->initialPassword);
        $auth = $this->services->sessionAuth();
        $this->assertRefused(fn () => $auth->signIn('nia@example.com', (string) $added->initialPassword, '10.0.0.9', 'test'), 422, 'validation_failed');
        self::assertTrue($auth->signIn('nia@example.com', (string) $again->initialPassword, '10.0.0.9', 'test')['user']->mustChangePassword);
        self::assertTrue($again->membership->userInvited);

        // Signed in once but not yet chosen: the owner may still replace it (the person may have lost it).
        $third = $service->newInitialPassword($owner, $tenant->publicId, $added->membership->publicId);
        self::assertTrue($auth->signIn('nia@example.com', (string) $third->initialPassword, '10.0.0.9', 'test')['user']->mustChangePassword);
    }

    public function testNoInitialPasswordForAnAccountThatIsInUseOrBelongsToAnotherTenant(): void
    {
        $tenant = $this->tenant();
        $other = $this->tenant('Other');
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $service = $this->services->membershipService();

        // An existing account, attached: no password now, and none later.
        $pat = $this->plainUser('pat@example.com');
        $patHash = (string) $this->db->value('SELECT password_hash FROM users WHERE id = ?', [$pat->id]);
        $patMembership = $service->add($owner, $tenant->publicId, ['email' => 'pat@example.com'])->membership;
        $this->assertRefused(fn () => $service->newInitialPassword($owner, $tenant->publicId, $patMembership->publicId), 409, 'account_in_use');
        self::assertSame($patHash, (string) $this->db->value('SELECT password_hash FROM users WHERE id = ?', [$pat->id]), 'an owner cannot get a password for an account in use');

        // An account another tenant invited: this tenant can attach it, but never give it a password.
        $theirs = $service->add($this->operatorActor(), $other->publicId, ['email' => 'shared@example.com', 'name' => 'Shared']);
        $shared = $service->add($owner, $tenant->publicId, ['email' => 'shared@example.com', 'name' => 'Ignored']);
        self::assertNull($shared->initialPassword, 'attaching an invited account gives no password either');
        $this->assertRefused(fn () => $service->newInitialPassword($owner, $tenant->publicId, $shared->membership->publicId), 409, 'account_in_use');
        self::assertTrue($this->services->sessionAuth()->signIn('shared@example.com', (string) $theirs->initialPassword, '10.0.0.9', 'test')['user']->mustChangePassword, 'their password still works');

        // An account whose person chose their own password: an owner cannot reset it.
        $nia = $service->add($owner, $tenant->publicId, ['email' => 'nia@example.com', 'name' => 'Nia New']);
        $signedIn = $this->services->sessionAuth()->signIn('nia@example.com', (string) $nia->initialPassword, '10.0.0.9', 'test');
        $this->services->userService()->choosePassword($this->services->sessionAuth()->actorFor($signedIn['user']), ['password' => 'a fine new password'], $signedIn['session']->id);
        $this->assertRefused(fn () => $service->newInitialPassword($owner, $tenant->publicId, $nia->membership->publicId), 409, 'account_in_use');
        self::assertNotNull($this->services->sessionAuth()->signIn('nia@example.com', 'a fine new password', '10.0.0.9', 'test')['token']);

        // An operator's account, attached to a tenant: never.
        $this->operator('ops@example.com');
        $ops = $service->add($this->operatorActor(), $tenant->publicId, ['email' => 'ops@example.com'])->membership;
        $this->assertRefused(fn () => $service->newInitialPassword($this->operatorActor(), $tenant->publicId, $ops->publicId), 409, 'account_in_use');
    }

    public function testOnlyRolesThatMayManageTheMemberGetAnInitialPassword(): void
    {
        $tenant = $this->tenant();
        $service = $this->services->membershipService();
        $invitedOwner = $service->add($this->operatorActor(), $tenant->publicId, ['email' => 'boss@example.com', 'name' => 'Boss', 'role' => 'owner']);
        $member = $this->actorFor($this->member($tenant, 'member'));
        $this->assertRefused(fn () => $service->newInitialPassword($member, $tenant->publicId, $invitedOwner->membership->publicId), 403, 'missing_scope');
        $key = $this->key($tenant, [Scope::MEMBERS_READ, Scope::MEMBERS_WRITE]);
        $this->assertRefused(fn () => $service->newInitialPassword($key['actor'], $tenant->publicId, $invitedOwner->membership->publicId), 403, 'role_escalation');
    }

    public function testRemovingTheMembershipLeavesTheAccountAndStopsNewPasswords(): void
    {
        $tenant = $this->tenant();
        $op = $this->operatorActor();
        $service = $this->services->membershipService();
        $added = $service->add($op, $tenant->publicId, ['email' => 'nia@example.com', 'name' => 'Nia New']);

        $service->delete($op, $tenant->publicId, $added->membership->publicId);
        $this->assertRefused(fn () => $service->newInitialPassword($op, $tenant->publicId, $added->membership->publicId), 409, 'deleted');
        self::assertNotNull($this->services->userRepository()->liveByEmail('nia@example.com'), 'removing the membership leaves the account; an operator deletes it on the Users page');
    }

    public function testTheMembersListShowsWhoHasNotChosenAPassword(): void
    {
        $tenant = $this->tenant();
        $op = $this->operatorActor();
        $service = $this->services->membershipService();
        $service->add($op, $tenant->publicId, ['email' => 'nia@example.com', 'name' => 'Nia New']);
        $this->member($tenant, 'viewer', 'pat@example.com');
        [, , $legacy] = $this->legacyInvite($tenant, 'old@example.com');
        $list = $this->call($op, 'members.list', ['tenant' => $tenant->publicId]);
        $invited = array_column($list->body['data'], 'invited', 'email');
        ksort($invited);
        self::assertSame(['nia@example.com' => true, 'old@example.com' => true, 'pat@example.com' => false], $invited);
        self::assertTrue($legacy->userInvited);
    }

    // --- Set-password links handed out before initial passwords --------------------------------------

    public function testALinkHandedOutBeforeStillSetsThePasswordOnceAndCannotBeReplayed(): void
    {
        $tenant = $this->tenant();
        [$user, $token] = $this->legacyInvite($tenant, 'old@example.com');
        $links = $this->services->setPasswordLinks();

        self::assertSame('old@example.com', $links->accountFor($token, '10.0.0.9')?->email);
        $done = $links->complete($token, ['password' => 'a fine new password'], '10.0.0.9', 'test');
        self::assertSame($user->id, $done['user']->id);
        self::assertTrue($done['user']->hasPassword());
        self::assertFalse($done['user']->mustChangePassword, 'a password set through a link is the person\'s own');
        self::assertNotNull($this->services->sessionAuth()->resolve($done['token']), 'the person is signed in');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM password_tokens'), 'a used link is deleted');

        self::assertNull($links->accountFor($token, '10.0.0.9'));
        $this->assertRefused(fn () => $links->complete($token, ['password' => 'an attacker password'], '10.0.0.9', 'test'), 409, 'link_invalid');
    }

    public function testANewInitialPasswordReplacesALinkHandedOutBefore(): void
    {
        $tenant = $this->tenant();
        [, $token, $membership] = $this->legacyInvite($tenant, 'old@example.com');
        $again = $this->services->membershipService()->newInitialPassword($this->operatorActor(), $tenant->publicId, $membership->publicId);

        self::assertNull($this->services->setPasswordLinks()->accountFor($token, '10.0.0.9'), 'the link stopped working');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM password_tokens'));
        self::assertTrue($this->services->sessionAuth()->signIn('old@example.com', (string) $again->initialPassword, '10.0.0.9', 'test')['user']->mustChangePassword);
    }

    public function testALinkExpiresAfterSeventyTwoHoursAndThePruneJobRemovesIt(): void
    {
        $tenant = $this->tenant();
        [, $token] = $this->legacyInvite($tenant, 'late@example.com');
        $links = $this->services->setPasswordLinks();

        $this->clock->advance('PT71H59M');
        self::assertNotNull($links->accountFor($token, '10.0.0.9'), 'still valid just before 72 hours');
        $this->clock->advance('PT1M');
        self::assertNull($links->accountFor($token, '10.0.0.9'));
        $this->assertRefused(fn () => $links->complete($token, ['password' => 'a fine new password'], '10.0.0.9', 'test'), 409, 'link_invalid');
        self::assertSame(1, $this->services->passwordTokenRepository()->deleteExpired($this->clock->now()));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM password_tokens'));
    }

    public function testUnknownAndMalformedTokensGetOneNeutralAnswerAndAreRateLimited(): void
    {
        $links = $this->services->setPasswordLinks();
        $wrong = rtrim(strtr(base64_encode(random_bytes(32)), '+/', '-_'), '=');
        self::assertNull($links->accountFor($wrong, '10.0.0.7'));
        self::assertNull($links->accountFor('short', '10.0.0.7'));
        $failure = $this->assertRefused(fn () => $links->complete($wrong, ['password' => 'a fine new password'], '10.0.0.7', 'test'), 409, 'link_invalid');
        self::assertSame(SetPasswordLinks::INVALID, $failure->detail);
        for ($i = 0; $i < 7; $i++) {
            $links->accountFor($wrong, '10.0.0.7');
        }
        $this->assertRefused(fn () => $links->accountFor($wrong, '10.0.0.7'), 429, 'too_many_requests');
        self::assertNull($links->accountFor($wrong, '10.0.0.8'), 'another address is not limited');
    }

    public function testErasingTheUserErasesALinkHandedOutBefore(): void
    {
        $tenant = $this->tenant();
        $op = $this->operatorActor();
        [$user, $token] = $this->legacyInvite($tenant, 'old@example.com');
        $users = $this->services->userService();
        $users->delete($op, $user->publicId);
        self::assertNull($this->services->setPasswordLinks()->accountFor($token, '10.0.0.9'), 'a deleted account\'s link does not work');
        $preview = $users->previewHardDelete($op, $user->publicId);
        self::assertSame(1, array_column($preview['will_delete'], 'count', 'type')['set_password_link']);
        $users->hardDelete($op, $user->publicId, $preview['confirm_token']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM password_tokens'));
    }

    /**
     * An account as "Add member" made it before initial passwords: no usable password, a membership and an
     * unused set-password link.
     *
     * @return array{0: User, 1: string, 2: Membership} the account, the link's token and the membership
     */
    private function legacyInvite(Tenant $tenant, string $email): array
    {
        $user = $this->services->userRepository()->create(['email' => $email, 'name' => 'Old Invite', 'password_hash' => User::unusablePasswordHash(), 'is_operator' => 0, 'theme' => 'system'], Actor::system());
        $this->services->membershipRepository()->create(['user_id' => $user->id, 'role' => 'member'], Actor::system(), $tenant->id);
        $membership = $this->services->membershipService()->list($this->operatorActor(), $tenant->publicId, new \Mailkern\Db\ListQuery(search: $email))->items[0];
        $link = $this->services->setPasswordLinks()->issue($user);
        return [$user, substr($link['path'], strlen(SetPasswordLinks::PATH)), $membership];
    }

    /** @return array{0: string, 1: string} the pointer and code of the first field error */
    private function refusal(\Closure $call): array
    {
        $failure = $this->assertRefused($call, 422, 'validation_failed');
        return [(string) $failure->extra['errors'][0]['pointer'], (string) $failure->extra['errors'][0]['code']];
    }
}
