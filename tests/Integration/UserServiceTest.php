<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\AppTestCase;

/** Users and sessions: CRUD, the last-operator guard and the delete rules of docs/PLAN.md section 5. */
final class UserServiceTest extends AppTestCase
{
    public function testCreateStoresAnArgon2HashAndRefusesATakenEmail(): void
    {
        $user = $this->plainUser('Pat@Example.com');
        self::assertSame('pat@example.com', $user->email);
        self::assertStringStartsWith('$argon2id$', $user->passwordHash);
        self::assertTrue(password_verify(self::PASSWORD, $user->passwordHash));
        self::assertArrayNotHasKey('password_hash', $user->toApi());
        $refusal = $this->assertRefused(fn () => $this->plainUser('PAT@example.com'), 422, 'validation_failed');
        self::assertSame('taken', $refusal->extra['errors'][0]['code']);
    }

    public function testOnlyOperatorsManageUsers(): void
    {
        $person = $this->actorFor($this->plainUser());
        $other = $this->plainUser('other@example.com');
        $this->assertRefused(fn () => $this->services->userService()->get($person, $other->publicId), 403, 'operator_required');
        $this->assertRefused(fn () => $this->services->userService()->create($person, ['email' => 'x@example.com', 'name' => 'X', 'password' => 'long enough secret']), 403, 'operator_required');
    }

    public function testTheLastActiveOperatorCanBeNeitherDeletedNorDemoted(): void
    {
        $only = $this->operator();
        $service = $this->services->userService();
        $this->assertRefused(fn () => $service->delete(Actor::system(), $only->publicId), 409, 'last_operator');
        $this->assertRefused(fn () => $service->update(Actor::system(), $only->publicId, 1, ['is_operator' => false]), 409, 'last_operator');

        $second = $this->operator('second@example.com');
        $service->delete(Actor::system(), $only->publicId);
        $this->assertRefused(fn () => $service->delete(Actor::system(), $second->publicId), 409, 'last_operator');
    }

    public function testSoftDeleteRevokesEverySessionAndRestoreDoesNotBringThemBack(): void
    {
        $this->operator();
        $user = $this->plainUser();
        $first = $this->signIn($user);
        $this->signIn($user);
        $service = $this->services->userService();

        $deleted = $service->delete(Actor::system(), $user->publicId);
        self::assertNotNull($deleted->deletedAt);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM sessions WHERE user_id = ?', [$user->id]));
        self::assertNull($this->services->sessionAuth()->resolve($first['token']));
        $this->assertRefused(fn () => $this->services->sessionAuth()->signIn($user->email, self::PASSWORD, '10.0.0.9', 'ua'), 422, 'validation_failed');

        $service->restore(Actor::system(), $user->publicId);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM sessions WHERE user_id = ?', [$user->id]));
        self::assertNull($this->services->sessionAuth()->resolve($first['token']));
        self::assertNotNull($this->services->sessionAuth()->resolve($this->signIn($user)['token']), 'The user can sign in again.');
    }

    public function testAnEmailIsFreeOnceItsUserIsDeletedAndRestoreThenConflicts(): void
    {
        $this->operator();
        $service = $this->services->userService();
        $old = $this->plainUser('shared@example.com');
        $service->delete(Actor::system(), $old->publicId);
        $new = $this->plainUser('shared@example.com');
        self::assertNotSame($old->publicId, $new->publicId);
        $this->assertRefused(fn () => $service->restore(Actor::system(), $old->publicId), 409, 'restore_conflict');
        $this->assertRefused(fn () => $service->update(Actor::system(), $new->publicId, 1, ['email' => 'operator@example.com']), 422, 'validation_failed');
    }

    public function testAPasswordChangeByAnOperatorRevokesAllSessions(): void
    {
        $this->operator();
        $user = $this->plainUser();
        $this->signIn($user);
        $updated = $this->services->userService()->update(Actor::system(), $user->publicId, 1, ['password' => 'a fresh new secret']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM sessions WHERE user_id = ?', [$user->id]));
        self::assertTrue(password_verify('a fresh new secret', $updated->passwordHash));
    }

    public function testAProfilePasswordChangeKeepsOnlyTheCurrentSession(): void
    {
        $user = $this->plainUser();
        $current = $this->signIn($user);
        $other = $this->signIn($user);
        $me = $this->actorFor($user);
        $this->services->userService()->updateProfile($me, ['password' => 'a fresh new secret', 'current_password' => self::PASSWORD, 'theme' => 'dark'], $current['session_id']);
        self::assertNotNull($this->services->sessionAuth()->resolve($current['token']));
        self::assertNull($this->services->sessionAuth()->resolve($other['token']));
        self::assertSame('dark', $this->services->userService()->me($me)->theme);
    }

    public function testSessionsAreListedAndRevokedOnlyByTheirOwnerOrAnOperator(): void
    {
        $operator = $this->operator();
        $user = $this->plainUser();
        $stranger = $this->plainUser('stranger@example.com');
        $session = $this->signIn($user);
        $service = $this->services->userService();
        $sessions = $service->sessions($this->actorFor($user));
        self::assertCount(1, $sessions);
        $publicId = $sessions[0]->publicId;

        $this->assertRefused(fn () => $service->revokeSession($this->actorFor($stranger), $publicId), 404, 'not_found');
        $this->assertRefused(fn () => $service->sessions($this->actorFor($stranger), $user->publicId), 403, 'operator_required');
        self::assertCount(1, $service->sessions($this->actorFor($operator), $user->publicId));

        $service->revokeSession($this->actorFor($user), $publicId);
        self::assertNull($this->services->sessionAuth()->resolve($session['token']));
        $this->assertRefused(fn () => $service->revokeSession($this->actorFor($user), $publicId), 404, 'not_found');
    }

    public function testPermanentDeleteCascadesSessionsAndDetachesTheUserFromWhatItDid(): void
    {
        $this->operator();
        $doer = $this->operator('doer@example.com');
        $doerActor = $this->actorFor($doer);
        $tenant = $this->services->tenantService()->create($doerActor, ['name' => 'Made by the doer']);
        $this->services->membershipService()->create(Actor::system(), $tenant->publicId, ['email' => $doer->email, 'role' => 'member']); // not the only owner: that account could not be deleted (#707)
        $this->signIn($doer);
        $service = $this->services->userService();
        $service->delete(Actor::system(), $doer->publicId);

        $preview = $service->previewHardDelete(Actor::system(), $doer->publicId);
        self::assertSame(['session' => 0, 'membership' => 1, 'set_password_link' => 0, 'view_as' => 0, 'profile_picture' => 0], array_column($preview['will_delete'], 'count', 'type'));
        $detach = array_column($preview['will_detach'], 'count', 'type');
        self::assertSame(3, $detach['audit_event'], 'tenant.created, its platform record (#709) and user.signed_in');
        self::assertSame(1, $detach['record']);

        $service->hardDelete(Actor::system(), $doer->publicId, $preview['confirm_token']);
        self::assertNull($this->db->value('SELECT id FROM users WHERE id = ?', [$doer->id]));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM memberships WHERE user_id = ?', [$doer->id]), 'Its memberships went with it.');
        $row = $this->db->row('SELECT created_by_id, created_by_label FROM tenants WHERE id = ?', [$tenant->id]);
        self::assertSame([null, 'doer@example.com'], [$row['created_by_id'], $row['created_by_label']]);
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE actor_type = 'user' AND actor_id = ?", [$doer->id]));
        self::assertSame(3, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE actor_label = 'doer@example.com' AND actor_id IS NULL"), 'tenant.created, platform.tenant_created (#709) and user.signed_in keep the label');
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'user.erased' AND target_public_id = ?", [$doer->publicId]));
    }

    public function testPermanentDeleteCascadesLiveSessionsByForeignKey(): void
    {
        $this->operator();
        $user = $this->plainUser();
        $this->signIn($user);
        $this->db->execute('DELETE FROM users WHERE id = ?', [$user->id]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM sessions WHERE user_id = ?', [$user->id]));
    }

    public function testAConfirmTokenIsBoundToTheActorThatPreviewed(): void
    {
        $this->operator();
        $alice = $this->actorFor($this->operator('alice@example.com'));
        $bob = $this->actorFor($this->operator('bob@example.com'));
        $target = $this->plainUser();
        $service = $this->services->userService();
        $service->delete($alice, $target->publicId);
        $token = $service->previewHardDelete($alice, $target->publicId)['confirm_token'];
        $this->assertRefused(fn () => $service->hardDelete($bob, $target->publicId, $token), 409, 'confirmation_invalid');
        $service->hardDelete($alice, $target->publicId, $token);
        self::assertNull($this->db->value('SELECT id FROM users WHERE id = ?', [$target->id]));
    }
}
