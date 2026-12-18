<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/** GET /v1/me for each kind of caller, and a person's own profile and sessions. */
final class MeApiTest extends AppTestCase
{
    public function testAnApiKeySeesItsTenantItsKeyAndItsScopes(): void
    {
        $tenant = $this->tenant();
        $key = $this->key($tenant, [Scope::AUDIT_READ]);
        $me = $this->http('GET', '/v1/me', $key['secret']);
        self::assertSame(200, $me->status, $me->body);
        $this->assertMatchesResponseSchema('me.get', 200, $me->data());
        self::assertSame(['api_key', false, [Scope::AUDIT_READ], null], [$me->data()['actor_type'], $me->data()['is_operator'], $me->data()['scopes'], $me->data()['user']]);
        self::assertSame($tenant->publicId, $me->data()['tenant']['id']);
        self::assertSame($key['id'], $me->data()['api_key']['id']);
        self::assertNotNull($me->data()['api_key']['last_used_at']);
    }

    public function testAPersonSeesThemselves(): void
    {
        $person = $this->plainUser();
        $session = $this->signIn($person);
        $me = $this->httpAs($session, 'GET', '/v1/me');
        $this->assertMatchesResponseSchema('me.get', 200, $me->data());
        self::assertSame(['user', false, [], $person->publicId, null], [$me->data()['actor_type'], $me->data()['is_operator'], $me->data()['scopes'], $me->data()['user']['id'], $me->data()['tenant']]);

        $op = $this->httpAs($this->operatorSession(), 'GET', '/v1/me');
        self::assertSame([true, Scope::ALL], [$op->data()['is_operator'], $op->data()['scopes']]);
    }

    public function testNoCredentialsIsA401WithTheProblemShape(): void
    {
        $none = $this->http('GET', '/v1/me');
        self::assertSame(401, $none->status);
        $this->assertMatchesResponseSchema('me.get', 401, $none->data());
        self::assertSame(401, $this->httpAs(['token' => 'stale-token', 'csrf' => 'x'], 'GET', '/v1/me')->status);
    }

    public function testAPersonEditsTheirProfileAndAKeyCannot(): void
    {
        $person = $this->plainUser();
        $session = $this->signIn($person);
        $other = $this->signIn($person);

        $updated = $this->httpAs($session, 'PATCH', '/v1/me', ['name' => 'Pat Renamed', 'password' => 'a new long secret', 'current_password' => self::PASSWORD]);
        self::assertSame(200, $updated->status, $updated->body);
        $this->assertMatchesResponseSchema('me.update', 200, $updated->data());
        self::assertSame('Pat Renamed', $updated->data()['user']['name']);
        self::assertNotNull($this->services->sessionAuth()->resolve($session['token']), 'The session that changed the password stays.');
        self::assertNull($this->services->sessionAuth()->resolve($other['token']), 'Every other session ends.');

        $wrong = $this->httpAs($session, 'PATCH', '/v1/me', ['password' => 'another long secret', 'current_password' => 'not it']);
        self::assertSame(422, $wrong->status);
        $this->assertMatchesResponseSchema('me.update', 422, $wrong->data());

        $key = $this->key($this->tenant());
        $refused = $this->http('PATCH', '/v1/me', $key['secret'], ['name' => 'Key']);
        self::assertSame([403, 'user_required'], [$refused->status, $refused->data()['code']]);
        $this->assertMatchesResponseSchema('me.update', 403, $refused->data());
        self::assertSame(403, $this->http('GET', '/v1/me/sessions', $key['secret'])->status);
    }

    public function testAPersonListsAndRevokesTheirOwnSessionsOnly(): void
    {
        $person = $this->plainUser();
        $current = $this->signIn($person);
        $second = $this->signIn($person);
        $stranger = $this->signIn($this->plainUser('stranger@example.com'));

        $list = $this->httpAs($current, 'GET', '/v1/me/sessions');
        $this->assertMatchesResponseSchema('me.sessions.list', 200, $list->data());
        self::assertCount(2, $list->data()['data']);
        $byCurrent = array_column($list->data()['data'], 'current', 'id');
        self::assertSame(1, count(array_filter($byCurrent)));
        $otherId = array_search(false, $byCurrent, true);

        $notMine = $this->httpAs($stranger, 'DELETE', "/v1/me/sessions/$otherId");
        self::assertSame(404, $notMine->status);
        $this->assertMatchesResponseSchema('me.sessions.revoke', 404, $notMine->data());

        self::assertSame(204, $this->httpAs($current, 'DELETE', "/v1/me/sessions/$otherId")->status);
        self::assertNull($this->services->sessionAuth()->resolve($second['token']));
        self::assertNotNull($this->services->sessionAuth()->resolve($current['token']));
    }
}
