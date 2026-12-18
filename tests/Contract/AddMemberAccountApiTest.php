<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Auth\InitialPassword;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/**
 * POST /v1/tenants/{tenant}/members with an unknown address, POST …/initial-password and POST
 * /v1/me/password, over HTTP with a session and with a tenant key, every response against the contract.
 */
final class AddMemberAccountApiTest extends AppTestCase
{
    public function testAnUnknownAddressGetsAnAccountAndTheInitialPasswordIsInThatAnswerOnly(): void
    {
        $tenant = $this->tenant();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/v1/tenants/{$tenant->publicId}/members";

        $created = $this->httpAs($owner, 'POST', $base, ['email' => 'nia@example.com', 'name' => 'Nia New', 'role' => 'member']);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('members.create', 201, $created->body);
        self::assertTrue($created->data()['invited']);
        $password = (string) $created->data()['initial_password'];
        self::assertMatchesRegularExpression(InitialPassword::PATTERN, $password);
        self::assertArrayNotHasKey('set_password', $created->data(), 'no link any more');
        $id = $created->data()['id'];

        // Never readable again: not from get, not from the list.
        $got = $this->httpAs($owner, 'GET', "$base/$id");
        self::assertArrayNotHasKey('initial_password', $got->data());
        self::assertStringNotContainsString($password, $this->httpAs($owner, 'GET', $base)->body);

        $again = $this->httpAs($owner, 'POST', "$base/$id/initial-password");
        self::assertSame(200, $again->status, $again->body);
        $this->assertMatchesResponseSchema('members.initial_password', 200, $again->body);
        self::assertNotSame($password, $again->data()['initial_password']);

        // An existing account: attached, no password, so nothing about it is shown.
        $this->plainUser('pat@example.com');
        $attached = $this->httpAs($owner, 'POST', $base, ['email' => 'pat@example.com', 'name' => 'Ignored']);
        self::assertSame(201, $attached->status);
        $this->assertMatchesResponseSchema('members.create', 201, $attached->body);
        self::assertArrayNotHasKey('initial_password', $attached->data());
        self::assertSame('Pat Person', $attached->data()['name']);
        $refused = $this->httpAs($owner, 'POST', "$base/{$attached->data()['id']}/initial-password");
        self::assertSame(409, $refused->status);
        self::assertSame('account_in_use', $refused->data()['code']);
        $this->assertMatchesResponseSchema('members.initial_password', 409, $refused->body);
    }

    public function testASessionOnAnInitialPasswordMayOnlyReadItselfAndChooseAPassword(): void
    {
        $tenant = $this->tenant();
        $full = $this->key($tenant, Scope::ALL);
        $added = $this->http('POST', "/v1/tenants/{$tenant->publicId}/members", $full['secret'], ['email' => 'nia@example.com', 'name' => 'Nia New', 'role' => 'owner']);
        $initial = (string) $added->data()['initial_password'];
        $nia = $this->signInWith('nia@example.com', $initial);

        $me = $this->httpAs($nia, 'GET', '/v1/me');
        self::assertSame(200, $me->status, $me->body);
        $this->assertMatchesResponseSchema('me.get', 200, $me->body);
        self::assertTrue($me->data()['user']['must_change_password']);

        // Everything else waits, even for an owner: the tenant's members, the profile, MCP.
        foreach ([['GET', "/v1/tenants/{$tenant->publicId}/members", null], ['PATCH', '/v1/me', ['name' => 'Nia']], ['GET', '/v1/me/sessions', null]] as [$method, $path, $body]) {
            $held = $this->httpAs($nia, $method, $path, $body);
            self::assertSame([403, 'password_change_required'], [$held->status, $held->data()['code'] ?? null], "$method $path");
        }
        $mcp = $this->httpAs($nia, 'POST', '/mcp', ['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/list']);
        self::assertSame(403, $mcp->status);

        // 422: the rules, and not the initial password; checked against the contract.
        foreach ([[new \stdClass(), '/password'], [['password' => 'short'], '/password'], [['password' => $initial], '/password'], [['password' => 'a fine new password', 'extra' => 1], '/extra']] as [$body, $pointer]) {
            $invalid = $this->httpAs($nia, 'POST', '/v1/me/password', $body);
            self::assertSame(422, $invalid->status, json_encode($body));
            self::assertContains($pointer, array_column($invalid->data()['errors'], 'pointer'));
            $this->assertMatchesResponseSchema('me.choose_password', 422, $invalid->body);
        }

        $chosen = $this->httpAs($nia, 'POST', '/v1/me/password', ['password' => 'a fine new password']);
        self::assertSame(200, $chosen->status, $chosen->body);
        $this->assertMatchesResponseSchema('me.choose_password', 200, $chosen->body);
        self::assertFalse($chosen->data()['user']['must_change_password']);
        self::assertSame(200, $this->httpAs($nia, 'GET', "/v1/tenants/{$tenant->publicId}/members")->status, 'the session goes on with everything its role allows');

        $twice = $this->httpAs($nia, 'POST', '/v1/me/password', ['password' => 'another fine password']);
        self::assertSame([409, 'not_required'], [$twice->status, $twice->data()['code']]);
        $this->assertMatchesResponseSchema('me.choose_password', 409, $twice->body);
    }

    public function testChoosingAPasswordIsForSignedInPeopleOnly(): void
    {
        $tenant = $this->tenant();
        self::assertSame(401, $this->http('POST', '/v1/me/password', null, ['password' => 'a fine new password'])->status);
        $key = $this->key($tenant, Scope::ALL);
        $byKey = $this->http('POST', '/v1/me/password', $key['secret'], ['password' => 'a fine new password']);
        self::assertSame(403, $byKey->status, 'an API key has no password');
        $this->assertMatchesResponseSchema('me.choose_password', 403, $byKey->body);
        $op = $this->operatorSession();
        $opAnswer = $this->httpAs($op, 'POST', '/v1/me/password', ['password' => 'a fine new password']);
        self::assertSame([409, 'not_required'], [$opAnswer->status, $opAnswer->data()['code']], 'a person with their own password changes it on the profile');
    }

    public function testTheRefusalsOfBothMemberOperations(): void
    {
        $tenant = $this->tenant();
        $other = $this->tenant('Other');
        $base = "/v1/tenants/{$tenant->publicId}/members";
        $full = $this->key($tenant, Scope::ALL);
        $added = $this->http('POST', $base, $full['secret'], ['email' => 'nia@example.com', 'name' => 'Nia New']);
        self::assertSame(201, $added->status, $added->body);
        $reset = "$base/{$added->data()['id']}/initial-password";

        // 401 without credentials.
        foreach ([['POST', $base, ['email' => 'x@example.com', 'name' => 'X']], ['POST', $reset, null]] as [$method, $path, $body]) {
            $anonymous = $this->http($method, $path, null, $body);
            self::assertSame(401, $anonymous->status, "$method $path");
        }

        // 403 for a key without members:write.
        $reader = $this->key($tenant, [Scope::MEMBERS_READ]);
        $forbidden = $this->http('POST', $base, $reader['secret'], ['email' => 'x@example.com', 'name' => 'X']);
        self::assertSame([403, 'missing_scope'], [$forbidden->status, $forbidden->data()['code']]);
        $forbiddenReset = $this->http('POST', $reset, $reader['secret']);
        self::assertSame(403, $forbiddenReset->status);
        $this->assertMatchesResponseSchema('members.initial_password', 403, $forbiddenReset->body);
        self::assertNull($this->services->userRepository()->liveByEmail('x@example.com'));

        // 404 for another tenant's key, for both operations, and nothing is created or changed.
        $hash = (string) $this->db->value("SELECT password_hash FROM users WHERE email = 'nia@example.com'");
        $theirs = $this->key($other, Scope::ALL);
        self::assertSame(404, $this->http('POST', $base, $theirs['secret'], ['email' => 'x@example.com', 'name' => 'X'])->status);
        $notFound = $this->http('POST', $reset, $theirs['secret']);
        self::assertSame(404, $notFound->status);
        $this->assertMatchesResponseSchema('members.initial_password', 404, $notFound->body);
        self::assertNull($this->services->userRepository()->liveByEmail('x@example.com'));
        self::assertSame($hash, (string) $this->db->value("SELECT password_hash FROM users WHERE email = 'nia@example.com'"));

        // 422: no name for a new account, an operator flag, a name too long, a password of one's own.
        foreach ([
            [['email' => 'x@example.com'], '/name'],
            [['email' => 'x@example.com', 'name' => 'X', 'is_operator' => true], '/is_operator'],
            [['email' => 'x@example.com', 'name' => str_repeat('n', 121)], '/name'],
            [['email' => 'x@example.com', 'name' => 'X', 'password' => 'chosen by the owner'], '/password'],
        ] as [$body, $pointer]) {
            $invalid = $this->http('POST', $base, $full['secret'], $body);
            self::assertSame(422, $invalid->status, json_encode($body));
            self::assertContains($pointer, array_column($invalid->data()['errors'], 'pointer'));
            $this->assertMatchesResponseSchema('members.create', 422, $invalid->body);
        }
        self::assertNull($this->services->userRepository()->liveByEmail('x@example.com'));
    }

    public function testTheOldLinkOperationIsGone(): void
    {
        $tenant = $this->tenant();
        $full = $this->key($tenant, Scope::ALL);
        $added = $this->http('POST', "/v1/tenants/{$tenant->publicId}/members", $full['secret'], ['email' => 'nia@example.com', 'name' => 'Nia New']);
        self::assertSame(404, $this->http('POST', "/v1/tenants/{$tenant->publicId}/members/{$added->data()['id']}/set-password-link", $full['secret'])->status);
        self::assertSame(404, $this->http('POST', '/v1/set-password', null, ['password' => 'x'])->status, 'setting a password through a link is a page, not an API operation');
    }
}
