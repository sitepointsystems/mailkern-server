<?php

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tests\Support\AppTestCase;

/** /v1/users over HTTP with an operator's session. */
final class UsersApiTest extends AppTestCase
{
    public function testTheWholeLifecycleOverHttp(): void
    {
        $op = $this->operatorSession();
        $created = $this->httpAs($op, 'POST', '/v1/users', ['email' => 'New@Example.com', 'name' => 'New person', 'password' => self::PASSWORD]);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('users.create', 201, $created->data());
        self::assertSame('new@example.com', $created->data()['email']);
        // Neither the password nor its hash comes back; must_change_password is the only field naming it.
        self::assertStringNotContainsString(self::PASSWORD, $created->body);
        self::assertStringNotContainsString('$argon2', $created->body);
        self::assertSame(['must_change_password'], array_values(array_filter(array_keys($created->data()), static fn (string $k): bool => str_contains($k, 'password'))));
        $id = $created->data()['id'];
        $path = "/v1/users/$id";

        $taken = $this->httpAs($op, 'POST', '/v1/users', ['email' => 'new@example.com', 'name' => 'Twin', 'password' => 'a long enough secret']);
        self::assertSame(422, $taken->status);
        self::assertSame('taken', $taken->data()['errors'][0]['code']);
        $this->assertMatchesResponseSchema('users.create', 422, $taken->data());

        $this->assertMatchesResponseSchema('users.get', 200, $this->httpAs($op, 'GET', $path)->data());
        $this->assertMatchesResponseSchema('users.list', 200, $this->httpAs($op, 'GET', '/v1/users')->data());

        $updated = $this->httpAs($op, 'PATCH', $path, ['name' => 'Renamed', 'theme' => 'dark'], ['If-Match' => '"v1"']);
        self::assertSame(200, $updated->status, $updated->body);
        $this->assertMatchesResponseSchema('users.update', 200, $updated->data());

        $session = $this->signIn($this->services->userService()->get($this->operatorActor(), $id));
        $sessions = $this->httpAs($op, 'GET', "$path/sessions");
        self::assertSame(200, $sessions->status);
        self::assertCount(1, $sessions->data()['data']);
        self::assertFalse($sessions->data()['data'][0]['current']);
        $this->assertMatchesResponseSchema('users.sessions.list', 200, $sessions->data());
        $revoked = $this->httpAs($op, 'DELETE', "$path/sessions/{$sessions->data()['data'][0]['id']}");
        self::assertSame(204, $revoked->status);
        self::assertNull($this->services->sessionAuth()->resolve($session['token']));

        $deleted = $this->httpAs($op, 'DELETE', $path);
        self::assertSame(200, $deleted->status);
        $this->assertMatchesResponseSchema('users.delete', 200, $deleted->data());
        $restored = $this->httpAs($op, 'POST', "$path/restore");
        self::assertSame(200, $restored->status);
        $this->assertMatchesResponseSchema('users.restore', 200, $restored->data());

        $this->httpAs($op, 'DELETE', $path);
        $preview = $this->httpAs($op, 'POST', "$path/permanent-delete/preview");
        self::assertSame(200, $preview->status);
        $this->assertMatchesResponseSchema('users.permanent_delete_preview', 200, $preview->data());
        self::assertSame(204, $this->httpAs($op, 'DELETE', "$path/permanent", headers: ['Mailkern-Confirm' => $preview->data()['confirm_token']])->status);
        $this->assertMatchesResponseSchema('users.get', 404, $this->httpAs($op, 'GET', $path)->data());
    }

    public function testTheLastOperatorConflictOverHttp(): void
    {
        $self = $this->operator('only@example.com');
        $op = $this->signIn($self);
        $refused = $this->httpAs($op, 'DELETE', "/v1/users/{$self->publicId}");
        self::assertSame([409, 'last_operator'], [$refused->status, $refused->data()['code']]);
        $this->assertMatchesResponseSchema('users.delete', 409, $refused->data());
    }

    public function testApiKeysAndPeopleWhoAreNotOperatorsCannotManageUsers(): void
    {
        $key = $this->key($this->tenant());
        $person = $this->signIn($this->plainUser());
        self::assertSame(403, $this->http('GET', '/v1/users', $key['secret'])->status);
        self::assertSame(403, $this->httpAs($person, 'POST', '/v1/users', ['email' => 'x@example.com', 'name' => 'X', 'password' => 'a long enough secret'])->status);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM users'));
    }
}
