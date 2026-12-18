<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Auth\SessionAuth;
use Mailkern\Tests\Support\AppTestCase;

/** Sign-in, the session cookie, CSRF tokens and the failed sign-in limit. */
final class SessionAuthTest extends AppTestCase
{
    public function testASignInCreatesASessionThatResolvesUntilItExpires(): void
    {
        $user = $this->plainUser();
        $auth = $this->services->sessionAuth();
        $result = $auth->signIn(' PERSON@example.com ', self::PASSWORD, '10.2.2.2', 'Browser');
        self::assertSame($user->id, $result['user']->id);
        self::assertSame($auth->hashToken($result['token']), $this->db->value('SELECT token_hash FROM sessions WHERE id = ?', [$result['session']->id]));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM sessions WHERE token_hash = ?', [$result['token']]), 'The token itself is never stored.');
        self::assertNotNull($this->db->value('SELECT last_sign_in_at FROM users WHERE id = ?', [$user->id]));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'user.signed_in'"));

        self::assertSame($user->id, $auth->resolve($result['token'])['user']->id ?? null);
        self::assertNull($auth->resolve('wrong'));
        self::assertNull($auth->resolve(''));
        $this->clock->advance('P' . (SessionAuth::LIFETIME_DAYS + 1) . 'D');
        self::assertNull($auth->resolve($result['token']));
    }

    public function testSignOutEndsTheSession(): void
    {
        $session = $this->signIn($this->plainUser());
        $this->services->sessionAuth()->signOut($session['token']);
        self::assertNull($this->services->sessionAuth()->resolve($session['token']));
    }

    public function testAWrongPasswordAndAnUnknownUserAreRefusedAlike(): void
    {
        $this->plainUser();
        $auth = $this->services->sessionAuth();
        $wrong = $this->assertRefused(fn () => $auth->signIn('person@example.com', 'not the password', '10.2.2.2', 'B'), 422, 'validation_failed');
        $unknown = $this->assertRefused(fn () => $auth->signIn('nobody@example.com', self::PASSWORD, '10.2.2.2', 'B'), 422, 'validation_failed');
        self::assertSame($wrong->extra, $unknown->extra);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM sessions'));
    }

    public function testTooManyFailuresLockTheAddressForAWhile(): void
    {
        $this->plainUser();
        $auth = $this->services->sessionAuth();
        for ($i = 0; $i < SessionAuth::MAX_FAILURES; $i++) {
            $this->assertRefused(fn () => $auth->signIn('person@example.com', 'wrong password ' . $i, '10.3.3.' . $i, 'B'), 422, 'validation_failed');
        }
        $this->assertRefused(fn () => $auth->signIn('person@example.com', self::PASSWORD, '10.4.4.4', 'B'), 429, 'too_many_requests');
        $this->plainUser('other@example.com');
        self::assertNotSame('', $auth->signIn('other@example.com', self::PASSWORD, '10.4.4.4', 'B')['token'], 'Another address from the same IP address still signs in.');
    }

    public function testTooManyFailuresFromOneIpAddressLockThatAddress(): void
    {
        $this->plainUser();
        $auth = $this->services->sessionAuth();
        for ($i = 0; $i < SessionAuth::MAX_FAILURES; $i++) {
            $this->assertRefused(fn () => $auth->signIn("guess$i@example.com", 'wrong password', '10.5.5.5', 'B'), 422, 'validation_failed');
        }
        $this->assertRefused(fn () => $auth->signIn('person@example.com', self::PASSWORD, '10.5.5.5', 'B'), 429, 'too_many_requests');
        self::assertNotNull($auth->signIn('person@example.com', self::PASSWORD, '10.6.6.6', 'B')['token']);
    }

    public function testTheCsrfTokenBelongsToOneSession(): void
    {
        $user = $this->plainUser();
        $a = $this->signIn($user);
        $b = $this->signIn($user);
        $auth = $this->services->sessionAuth();
        self::assertTrue($auth->csrfValid($a['token'], $a['csrf']));
        self::assertFalse($auth->csrfValid($a['token'], $b['csrf']));
        self::assertFalse($auth->csrfValid($a['token'], ''));
        self::assertFalse($auth->csrfValid($a['token'], null));
    }
}
