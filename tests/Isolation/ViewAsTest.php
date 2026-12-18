<?php

declare(strict_types=1);

namespace Mailkern\Tests\Isolation;

use Mailkern\Auth\SessionAuth;
use Mailkern\Auth\ViewAs;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Users\User;

/**
 * View as (work item #334): only a platform operator, in their own admin UI session, may view as a user; never
 * as another operator, themselves or a deleted user. A tenant member, a tenant owner, a plain user, a tenant's
 * API key and a parent tenant's API key are refused. While it lasts the operator reaches exactly what the user
 * reaches, every action is recorded as "operator as user", the hard limits hold, and the banner names only the
 * two people. It ends on return, at its time limit, or when the user's password is replaced.
 */
final class ViewAsTest extends AppTestCase
{
    public function testOnlyAnOperatorMayStartAViewAs(): void
    {
        $tenant = $this->tenant('Acme');
        $target = $this->member($tenant, 'member', 'mailkern-target@example.com');
        $owner = $this->member($tenant, 'owner', 'owner@example.com');
        $member = $this->member($tenant, 'member', 'colleague@example.com');
        $plain = $this->plainUser('plain@example.com');
        $child = $this->services->tenantService()->createChild($this->operatorActor(), $tenant->publicId, ['name' => 'Child Co']);
        $childMember = $this->member($child, 'owner', 'child-owner@example.com');
        $path = "/v1/users/{$target->publicId}/view-as";

        foreach ([$owner, $member, $plain] as $person) {
            $refused = $this->httpAs($this->signIn($person), 'POST', $path);
            self::assertSame([403, 'operator_required'], [$refused->status, $refused->data()['code']], $person->email);
        }
        $parentKey = $this->key($tenant, Scope::ALL, 'Parent key');
        $refused = $this->http('POST', "/v1/users/{$childMember->publicId}/view-as", $parentKey['secret']);
        self::assertSame([403, 'operator_required'], [$refused->status, $refused->data()['code']], 'a parent tenant\'s key');
        $childKey = $this->key($child, Scope::ALL, 'Child key');
        self::assertSame(403, $this->http('POST', $path, $childKey['secret'])->status, 'a tenant\'s own key');

        // An operator outside the admin UI (the command line, MCP's operator) has no session to come back to.
        $operator = $this->operator('olivia@example.com');
        $cli = Actor::cli($operator->id, $operator->publicId, $operator->email);
        self::assertSame([409, 'session_required'], [$this->call($cli, 'users.view_as', ['user' => $target->publicId])->status, $this->call($cli, 'users.view_as', ['user' => $target->publicId])->body['code']]);
        self::assertNull($this->services->openApi()->operation('users.view_as')->mcpTool, 'not an MCP tool');
        self::assertNull($this->services->openApi()->operation('me.view_as_end')->mcpTool, 'not an MCP tool');

        $started = $this->httpAs($this->signIn($operator), 'POST', $path);
        self::assertSame(201, $started->status, $started->body);
        $this->assertMatchesResponseSchema('users.view_as', 201, $started->body);
        self::assertSame([$target->publicId, 'mailkern-target@example.com', ViewAs::MINUTES], [$started->data()['user_id'], $started->data()['user_email'], $started->data()['minutes']]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM audit_events WHERE action = ?', ['user.view_as_started']), 'nothing starts before the browser opens the URL');
    }

    public function testNeverAsAnOperatorOneselfOrADeletedUser(): void
    {
        $operator = $this->operator('olivia@example.com');
        $session = $this->signIn($operator);
        $other = $this->operator('oscar@example.com');
        $deleted = $this->plainUser('gone@example.com');
        $this->services->userService()->delete(Actor::system(), $deleted->publicId);

        $cases = [[$other, 403, 'target_is_operator'], [$operator, 409, 'own_account'], [$deleted, 409, 'deleted']];
        foreach ($cases as [$user, $status, $code]) {
            $refused = $this->httpAs($session, 'POST', "/v1/users/{$user->publicId}/view-as");
            self::assertSame([$status, $code], [$refused->status, $refused->data()['code']], $user->email);
        }
        self::assertSame(404, $this->httpAs($session, 'POST', '/v1/users/usr_01M8XWD5G0CKY98FJ243S5H2R9/view-as')->status);

        // A user made an operator between the start and the opening is refused at the opening too.
        $person = $this->plainUser('promoted@example.com');
        $url = $this->startUrl($session, $person);
        $this->services->userService()->update(Actor::system(), $person->publicId, 1, ['is_operator' => true]);
        self::assertSame(403, $this->browser($session, 'GET', $url)->status);
    }

    public function testTheStartUrlWorksOnceOnlyInTheOperatorsOwnSessionAndRunsOut(): void
    {
        $operator = $this->operator('olivia@example.com');
        $session = $this->signIn($operator);
        $target = $this->plainUser('mailkern-target@example.com');

        $url = $this->startUrl($session, $target);
        self::assertSame(404, $this->browser($this->signIn($operator), 'GET', $url)->status, 'another session of the same operator');
        self::assertSame(404, $this->browser($this->signIn($this->operator('oscar@example.com')), 'GET', $url)->status, 'another operator');
        self::assertSame(404, $this->browser($this->signIn($target), 'GET', $url)->status, 'the user themselves');
        self::assertSame(303, $this->browser($session, 'GET', $url)->status, 'the operator\'s own session');
        self::assertSame(404, $this->browser($session, 'GET', $url)->status, 'once');

        $late = $this->startUrl($session, $target);
        $this->clock->advance('PT' . (ViewAs::TICKET_SECONDS + 1) . 'S');
        self::assertSame(404, $this->browser($session, 'GET', $late)->status, 'after two minutes');
    }

    public function testWhileViewingAsTheOperatorActsAsTheUserWithinTheHardLimits(): void
    {
        $acme = $this->tenant('Acme');
        $globex = $this->tenant('Globex Secret Name');
        $target = $this->member($acme, 'owner', 'mailkern-target@example.com');
        $this->member($globex, 'owner', 'globex-owner@example.com');
        $operator = $this->operator('olivia@example.com');
        $view = $this->openViewAs($this->signIn($operator), $target);
        $as = $view['user'];

        // The user's own view: who they are, their tenant, and nothing else.
        $me = $this->httpAs($as, 'GET', '/v1/me');
        self::assertSame(200, $me->status, $me->body);
        $this->assertMatchesResponseSchema('me.get', 200, $me->body);
        self::assertSame(['mailkern-target@example.com', false], [$me->data()['user']['email'], $me->data()['is_operator']]);
        self::assertSame(['olivia@example.com', $operator->publicId], [$me->data()['view_as']['operator_email'], $me->data()['view_as']['operator_id']]);
        self::assertSame(200, $this->httpAs($as, 'GET', "/v1/tenants/{$acme->publicId}/members")->status);
        self::assertSame(404, $this->httpAs($as, 'GET', "/v1/tenants/{$globex->publicId}/members")->status, 'no other tenant');
        self::assertSame(403, $this->httpAs($as, 'GET', '/v1/tenants')->status, 'no operator rights');
        self::assertSame(403, $this->httpAs($as, 'GET', '/v1/users')->status, 'no operator rights');

        // Full impersonation: a change is made, and recorded as the operator acting as the user.
        $made = $this->httpAs($as, 'POST', "/v1/tenants/{$acme->publicId}/suppressions", ['email' => 'mailkern-blocked@example.org']);
        self::assertSame(201, $made->status, $made->body);
        self::assertSame('olivia@example.com as mailkern-target@example.com', $made->data()['created_by']);
        self::assertSame('olivia@example.com as mailkern-target@example.com', (string) $this->db->value("SELECT actor_label FROM audit_events WHERE action = 'suppression.created' ORDER BY id DESC LIMIT 1"));

        // The hard limits.
        $limits = [
            ['PATCH', '/v1/me', ['name' => 'Someone Else']],
            ['PATCH', '/v1/me', ['password' => 'mailkern another password', 'current_password' => self::PASSWORD]],
            ['POST', '/v1/me/password', ['password' => 'mailkern another password']],
            ['DELETE', '/v1/me/sessions/' . $view['session_public_id'], null],
            ['PUT', '/v1/me/picture', ['image' => 'aGk=']],
            ['DELETE', '/v1/me/picture', null],
            ['POST', "/v1/tenants/{$acme->publicId}/api-keys", ['name' => 'mailkern-new key', 'scopes' => [Scope::MESSAGES_WRITE]]],
            ['POST', "/v1/tenants/{$acme->publicId}/messages", ['from' => 'news@example.com', 'to' => ['someone@example.org'], 'subject' => 'Hi', 'text' => 'Hi']],
            ['POST', "/v1/users/{$target->publicId}/view-as", null],
        ];
        foreach ($limits as [$method, $path, $body]) {
            $refused = $this->httpAs($as, $method, $path, $body);
            self::assertSame([403, 'not_while_viewing_as'], [$refused->status, $refused->data()['code'] ?? null], "$method $path");
        }
        $key = $this->key($acme, Scope::ALL, 'mailkern-existing key');
        $refused = $this->httpAs($as, 'DELETE', "/v1/tenants/{$acme->publicId}/api-keys/{$key['id']}");
        self::assertSame([403, 'not_while_viewing_as'], [$refused->status, $refused->data()['code']]);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM messages'), 'nothing was sent as the user');
        $user = $this->services->userRepository()->byId($target->id);
        self::assertNotNull($user);
        self::assertSame('Pat Person', $user->name);
        self::assertTrue(password_verify(self::PASSWORD, $user->passwordHash), 'the password is still theirs');
    }

    public function testTheBannerNamesOnlyTheTwoPeopleAndTheFirstPageIsWhatTheUserSeesFirst(): void
    {
        $acme = $this->tenant('Acme');
        $this->tenant('Globex Secret Name');
        $created = $this->services->userService()->createAccount($this->operatorActor(), ['email' => 'mailkern-new@example.com', 'name' => 'Nia New']);
        $this->services->membershipService()->create(Actor::system(), $acme->publicId, ['email' => 'mailkern-new@example.com', 'role' => 'owner']);
        $operatorSession = $this->signIn($this->operator('olivia@example.com'));

        $opened = $this->browser($operatorSession, 'GET', $this->startUrl($operatorSession, $created->user));
        self::assertSame('/choose-password', $opened->headers['Location'], 'an account on an initial password starts at "Choose your password"');
        $as = $this->sessionFrom($opened, $operatorSession['token']);

        $first = $this->browser($as, 'GET', '/choose-password');
        self::assertSame(200, $first->status, $first->body);
        $x = $this->dom($first);
        self::assertSame(1, $x->query('//*[@data-view-as-preview]')->length);
        self::assertSame(1, $x->query('//form[@data-set-password]//fieldset[@disabled]')->length, 'the form is off');
        self::assertSame('/', $x->query('//a[@data-view-as-continue]')->item(0)?->getAttribute('href'));
        self::assertSame(403, $this->browser($as, 'POST', '/choose-password', ['password' => 'mailkern chosen by someone'])->status);
        self::assertTrue($this->services->userRepository()->byId($created->user->id)?->mustChangePassword);

        foreach (['/', '/profile', "/tenants/{$acme->publicId}/api-keys"] as $path) {
            $page = $this->browser($as, 'GET', $path);
            if ($page->status === 303) {
                $page = $this->browser($as, 'GET', (string) $page->headers['Location']);
            }
            self::assertSame(200, $page->status, "$path: " . $page->body);
            $banner = $this->dom($page)->query('//*[@data-view-as-banner]');
            self::assertSame(1, $banner->length, $path);
            $text = (string) $banner->item(0)?->textContent;
            self::assertStringContainsString('You are signed in as mailkern-new@example.com, by olivia@example.com', preg_replace('/\s+/', ' ', $text) ?? '');
            self::assertStringNotContainsString('Globex', $text);
            self::assertStringNotContainsString('Acme', $text);
            self::assertSame(1, $this->dom($page)->query('//form[@action="/view-as/return"]//button[@data-view-as-return]')->length, "$path: one click back");
            self::assertStringNotContainsString('Globex Secret Name', $page->body, "$path: nothing of another tenant");
        }
    }

    public function testReturnEndsTheViewAsAndBringsTheOperatorBack(): void
    {
        $operator = $this->operator('olivia@example.com');
        $operatorSession = $this->signIn($operator);
        $target = $this->plainUser('mailkern-target@example.com');
        $view = $this->openViewAs($operatorSession, $target);

        $back = $this->withBothCookies('POST', '/view-as/return', $view['user'], $operatorSession['token'], ['_csrf' => $view['user']['csrf']]);
        self::assertSame([303, '/users'], [$back->status, $back->headers['Location']]);
        self::assertSame($operatorSession['token'], $this->cookieValue($back, SessionAuth::COOKIE));
        self::assertSame('', $this->cookieValue($back, ViewAs::RETURN_COOKIE));
        self::assertNull($this->services->sessionAuth()->resolve($view['user']['token']), 'the view-as session is gone');
        self::assertNotNull($this->services->sessionAuth()->resolve($operatorSession['token']));

        $events = $this->db->rows("SELECT action, actor_label, target_public_id, ip, detail FROM audit_events WHERE action LIKE 'user.view_as_%' ORDER BY id");
        self::assertSame(['user.view_as_started', 'user.view_as_ended'], array_column($events, 'action'));
        self::assertSame(['olivia@example.com', 'olivia@example.com'], array_column($events, 'actor_label'));
        self::assertSame([$target->publicId, $target->publicId], array_column($events, 'target_public_id'));
        self::assertNotSame('', (string) $events[0]['ip'], 'the source address');
        self::assertSame('returned', json_decode((string) $events[1]['detail'], true)['reason']);

        // Signing out while viewing as is a return too: the operator stays signed in.
        $again = $this->openViewAs($operatorSession, $target);
        $out = $this->withBothCookies('POST', '/sign-out', $again['user'], $operatorSession['token'], ['_csrf' => $again['user']['csrf']]);
        self::assertSame('/users', $out->headers['Location']);
        self::assertNotNull($this->services->sessionAuth()->resolve($operatorSession['token']));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM view_as WHERE end_reason = 'returned' AND id = (SELECT MAX(id) FROM view_as)"));

        $api = $this->openViewAs($operatorSession, $target);
        self::assertSame(204, $this->httpAs($api['user'], 'DELETE', '/v1/me/view-as')->status);
        self::assertNull($this->services->sessionAuth()->resolve($api['user']['token']));
        self::assertSame([409, 'not_viewing_as'], [$this->httpAs($operatorSession, 'DELETE', '/v1/me/view-as')->status, $this->httpAs($operatorSession, 'DELETE', '/v1/me/view-as')->data()['code']]);
    }

    public function testTheViewAsEndsAtItsTimeLimitAndWhenThePasswordIsReplaced(): void
    {
        $operatorSession = $this->signIn($this->operator('olivia@example.com'));
        $target = $this->plainUser('mailkern-target@example.com');
        $view = $this->openViewAs($operatorSession, $target);

        $this->clock->advance('PT' . (ViewAs::MINUTES + 1) . 'M');
        self::assertNull($this->services->sessionAuth()->resolve($view['user']['token']));
        $page = $this->withBothCookies('GET', '/profile', $view['user'], $operatorSession['token']);
        self::assertSame('/users', $page->headers['Location'], 'back to the operator\'s own account');
        self::assertSame($operatorSession['token'], $this->cookieValue($page, SessionAuth::COOKIE));
        self::assertSame('expired', (string) $this->db->value("SELECT end_reason FROM view_as ORDER BY id DESC LIMIT 1"));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'user.view_as_ended'"));

        // The prune job ends those nobody came back from.
        $this->openViewAs($operatorSession, $target);
        $this->clock->advance('PT' . (ViewAs::MINUTES + 1) . 'M');
        self::assertSame(1, $this->services->viewAs()->endExpired());
        self::assertSame(0, $this->services->viewAs()->endExpired(), 'once');

        // A new initial password ends a running view-as at once.
        $running = $this->openViewAs($operatorSession, $target);
        $this->services->userService()->newInitialPassword($this->operatorActor(), $target->publicId);
        self::assertNull($this->services->sessionAuth()->resolve($running['user']['token']));
        self::assertSame('ended', (string) $this->db->value("SELECT end_reason FROM view_as ORDER BY id DESC LIMIT 1"));
    }

    /** @param array{token: string, csrf: string} $operatorSession */
    private function startUrl(array $operatorSession, User $target): string
    {
        $started = $this->httpAs($operatorSession, 'POST', "/v1/users/{$target->publicId}/view-as");
        self::assertSame(201, $started->status, $started->body);
        return (string) $started->data()['start_url'];
    }

    /**
     * Opens a view-as in the operator's browser, through the Users page's form.
     *
     * @param array{token: string, csrf: string} $operatorSession
     * @return array{user: array{token: string, csrf: string}, session_public_id: string}
     */
    private function openViewAs(array $operatorSession, User $target): array
    {
        $form = $this->browser($operatorSession, 'POST', "/users/{$target->publicId}/view-as");
        self::assertSame(303, $form->status, $form->body);
        $opened = $this->browser($operatorSession, 'GET', (string) $form->headers['Location']);
        self::assertSame(303, $opened->status, $opened->body);
        $user = $this->sessionFrom($opened, $operatorSession['token']);
        $found = $this->services->sessionAuth()->resolve($user['token']);
        self::assertNotNull($found);
        return ['user' => $user, 'session_public_id' => $found['session']->publicId];
    }

    /** @return array{token: string, csrf: string} */
    private function sessionFrom(Response $opened, string $operatorToken): array
    {
        $token = $this->cookieValue($opened, SessionAuth::COOKIE);
        self::assertNotNull($token);
        self::assertNotSame($operatorToken, $token);
        self::assertSame($operatorToken, $this->cookieValue($opened, ViewAs::RETURN_COOKIE), 'the operator\'s session waits in its own cookie');
        return ['token' => $token, 'csrf' => $this->services->sessionAuth()->csrfToken($token)];
    }

    /**
     * @param array{token: string, csrf: string} $session
     * @param array<string, mixed> $form
     */
    private function withBothCookies(string $method, string $path, array $session, string $operatorToken, array $form = []): Response
    {
        return $this->services->httpKernel()->handle(new Request($method, $path, 'ui-' . bin2hex(random_bytes(4)), ['user-agent' => 'PHPUnit browser', 'host' => 'mailkern.example'], [], '', [SessionAuth::COOKIE => $session['token'], ViewAs::RETURN_COOKIE => $operatorToken], $form, '10.0.0.4'));
    }

    private function cookieValue(Response $response, string $name): ?string
    {
        foreach ($response->cookies as $raw) {
            if (str_starts_with($raw, $name . '=')) {
                return explode(';', substr($raw, strlen($name) + 1), 2)[0];
            }
        }
        return null;
    }
}
