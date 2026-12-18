<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Auth\InitialPassword;
use Mailkern\Kernel\Logger;
use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\AppTestCase;

/**
 * A platform operator creates a user and gets the password as text, once (work item #334): no link and no
 * e-mail. The password is stored hashed only, never in a log, an audit event or a later answer, and must be
 * replaced at the first sign-in. The same holds for "New initial password", over the API and over MCP.
 */
final class UserInitialPasswordTest extends AppTestCase
{
    public function testCreatingAUserWithoutAPasswordReturnsAnInitialPasswordOnce(): void
    {
        $operator = $this->operatorSession();
        $created = $this->httpAs($operator, 'POST', '/v1/users', ['email' => 'Mailkern-New@Example.com', 'name' => 'Nia New']);
        self::assertSame(201, $created->status, $created->body);
        $this->assertMatchesResponseSchema('users.create', 201, $created->body);
        $body = $created->data();
        $password = (string) $body['initial_password'];
        self::assertMatchesRegularExpression(InitialPassword::PATTERN, $password);
        self::assertSame(['mailkern-new@example.com', true, false], [$body['email'], $body['must_change_password'], $body['is_operator']]);

        $hash = (string) $this->db->value('SELECT password_hash FROM users WHERE public_id = ?', [$body['id']]);
        self::assertStringStartsWith('$argon2id$', $hash);
        self::assertTrue(password_verify($password, $hash));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM password_tokens'), 'no link');

        // Never again: not in the user, not in the list.
        $again = $this->httpAs($operator, 'GET', "/v1/users/{$body['id']}");
        self::assertArrayNotHasKey('initial_password', $again->data());
        self::assertStringNotContainsString($password, $again->body);
        self::assertStringNotContainsString($password, $this->httpAs($operator, 'GET', '/v1/users')->body);

        // It signs in, and only to choose a password of one's own.
        $session = $this->signInWith('mailkern-new@example.com', $password);
        self::assertSame([403, 'password_change_required'], [$this->httpAs($session, 'GET', '/v1/tenants/x/members')->status, $this->httpAs($session, 'GET', '/v1/tenants/x/members')->data()['code']]);
        self::assertSame(200, $this->httpAs($session, 'POST', '/v1/me/password', ['password' => 'mailkern my own password'])->status);
        self::assertFalse($this->services->userRepository()->liveByEmail('mailkern-new@example.com')?->mustChangePassword);
    }

    public function testATypedPasswordIsNotEchoedAndMustAlsoBeReplaced(): void
    {
        $created = $this->call($this->operatorActor(), 'users.create', [], [], ['email' => 'typed@example.com', 'name' => 'Ty Ped', 'password' => 'mailkern typed by an operator']);
        self::assertSame(201, $created->status, json_encode($created->body));
        self::assertArrayNotHasKey('initial_password', $created->body);
        self::assertTrue($created->body['must_change_password'], 'someone else chose it');
        self::assertFalse($this->plainUser('seeded@example.com')->mustChangePassword, 'the server itself (the seed and the tests) may set a final password');

        // An operator setting another user's password: the same.
        $user = $this->plainUser('person2@example.com');
        $this->services->userService()->update($this->operatorActor(), $user->publicId, $user->version, ['password' => 'mailkern set by an operator']);
        self::assertTrue($this->services->userRepository()->byId($user->id)?->mustChangePassword);
    }

    public function testANewInitialPasswordReplacesThePasswordAndSignsTheUserOut(): void
    {
        $operator = $this->operator('olivia@example.com');
        $session = $this->signIn($operator);
        $user = $this->plainUser('mailkern-person@example.com');
        $theirs = $this->signIn($user);

        $made = $this->httpAs($session, 'POST', "/v1/users/{$user->publicId}/initial-password");
        self::assertSame(200, $made->status, $made->body);
        $this->assertMatchesResponseSchema('users.initial_password', 200, $made->body);
        $password = (string) $made->data()['initial_password'];
        self::assertMatchesRegularExpression(InitialPassword::PATTERN, $password);
        self::assertTrue($made->data()['must_change_password']);
        self::assertNull($this->services->sessionAuth()->resolve($theirs['token']), 'signed out everywhere');
        $this->assertRefused(fn () => $this->services->sessionAuth()->signIn('mailkern-person@example.com', self::PASSWORD, '10.0.0.9', 't'), 422, 'validation_failed');
        self::assertTrue($this->services->sessionAuth()->signIn('mailkern-person@example.com', $password, '10.0.0.9', 't')['user']->mustChangePassword);

        $own = $this->httpAs($session, 'POST', "/v1/users/{$operator->publicId}/initial-password");
        self::assertSame([409, 'own_account'], [$own->status, $own->data()['code']]);
        $this->services->userService()->delete(Actor::system(), $user->publicId);
        self::assertSame(409, $this->httpAs($session, 'POST', "/v1/users/{$user->publicId}/initial-password")->status);
        $member = $this->signIn($this->plainUser('plain@example.com'));
        self::assertSame(403, $this->httpAs($member, 'POST', "/v1/users/{$operator->publicId}/initial-password")->status, 'operators only');
    }

    public function testThePasswordIsNeverInTheLogTheAuditTrailOrALaterAnswer(): void
    {
        $log = fopen('php://memory', 'w+b');
        self::assertIsResource($log);
        $this->services->useLogger(new Logger('debug', $log));
        $operator = $this->operatorSession();

        $first = (string) $this->httpAs($operator, 'POST', '/v1/users', ['email' => 'mailkern-leak@example.com', 'name' => 'Lee Leak'])->data()['initial_password'];
        $id = (string) $this->db->value('SELECT public_id FROM users WHERE email = ?', ['mailkern-leak@example.com']);
        $second = (string) $this->httpAs($operator, 'POST', "/v1/users/$id/initial-password")->data()['initial_password'];
        // A failing request with the password in it is not echoed either.
        $this->httpAs($operator, 'POST', '/v1/users', ['email' => 'mailkern-leak@example.com', 'name' => 'Lee Leak', 'password' => $second]);
        $session = $this->signInWith('mailkern-leak@example.com', $second);
        $this->httpAs($session, 'GET', '/v1/me');

        rewind($log);
        $logged = (string) stream_get_contents($log);
        $audit = json_encode($this->db->rows('SELECT * FROM audit_events'), JSON_THROW_ON_ERROR);
        $later = $this->httpAs($operator, 'GET', "/v1/users/$id")->body . $this->httpAs($operator, 'GET', '/v1/users')->body . $this->httpAs($operator, 'GET', '/v1/audit-events')->body . $this->httpAs($session, 'GET', '/v1/me')->body;
        foreach ([$first, $second] as $password) {
            self::assertStringNotContainsString($password, $logged);
            self::assertStringNotContainsString($password, $audit);
            self::assertStringNotContainsString($password, $later);
        }
        $created = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'user.created' AND target_public_id = ?", [$id]), true);
        self::assertTrue($created['initial_password_issued']);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'user.initial_password_issued'"));
    }

    public function testTheMcpToolsReturnTheInitialPasswordOnce(): void
    {
        $operator = $this->operatorActor();
        $tools = array_column($this->rpc($operator, 'tools/list')['result']['tools'], null, 'name');
        self::assertArrayHasKey('users_initial_password', $tools);
        self::assertNotContains('password', $tools['users_create']['inputSchema']['required'] ?? []);
        self::assertStringContainsString('initial_password', $tools['users_create']['description']);
        self::assertArrayNotHasKey('users_view_as', $tools, 'view as needs the operator\'s own browser session');

        $created = $this->tool($operator, 'users_create', ['email' => 'mailkern-mcp@example.com', 'name' => 'Em Cee']);
        self::assertFalse($created['isError'], json_encode($created));
        $password = (string) $created['structuredContent']['initial_password'];
        self::assertMatchesRegularExpression(InitialPassword::PATTERN, $password);
        $id = (string) $created['structuredContent']['id'];
        self::assertArrayNotHasKey('initial_password', $this->tool($operator, 'users_get', ['user' => $id])['structuredContent']);

        $again = $this->tool($operator, 'users_initial_password', ['user' => $id]);
        self::assertFalse($again['isError'], json_encode($again));
        self::assertNotSame($password, $again['structuredContent']['initial_password']);
        self::assertTrue($this->services->sessionAuth()->signIn('mailkern-mcp@example.com', (string) $again['structuredContent']['initial_password'], '10.0.0.9', 't')['user']->mustChangePassword);
    }

    /** @return array<string, mixed> */
    private function rpc(Actor $actor, string $method, array $params = []): array
    {
        $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => $method, 'params' => $params], $actor);
        self::assertIsArray($answer);
        return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true, 64, JSON_THROW_ON_ERROR);
    }

    /** @return array<string, mixed> */
    private function tool(Actor $actor, string $name, array $arguments): array
    {
        $answer = $this->rpc($actor, 'tools/call', ['name' => $name, 'arguments' => $arguments]);
        self::assertArrayHasKey('result', $answer, json_encode($answer));
        return $answer['result'];
    }
}
