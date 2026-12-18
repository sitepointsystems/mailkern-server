<?php

declare(strict_types=1);

namespace Mailkern\Tests\Support;

use Mailkern\Api\ApiResult;
use Mailkern\Api\SchemaValidator;
use Mailkern\Auth\SessionAuth;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Users\User;

/**
 * Integration tests that act through the application: fixtures for operators, users, tenants and API
 * keys, operation calls, HTTP requests through the real kernel (with an API key or a signed-in
 * session) and response checks against the OpenAPI schemas.
 */
abstract class AppTestCase extends IntegrationTestCase
{
    protected const string PASSWORD = 'correct horse battery';

    private int $sequence = 0;

    protected function operator(string $email = 'operator@example.com'): User
    {
        return $this->services->userService()->create(Actor::system(), ['email' => $email, 'name' => 'Olivia Operator', 'password' => self::PASSWORD, 'is_operator' => true]);
    }

    protected function plainUser(string $email = 'person@example.com'): User
    {
        return $this->services->userService()->create(Actor::system(), ['email' => $email, 'name' => 'Pat Person', 'password' => self::PASSWORD]);
    }

    protected function actorFor(User $user): Actor
    {
        return $this->services->sessionAuth()->actorFor($user, '10.0.0.1');
    }

    /** A new person who is a member of the tenant with the role, added by an operator. */
    protected function member(Tenant $tenant, string $role = 'member', ?string $email = null): User
    {
        $user = $this->plainUser($email ?? 'member' . (++$this->sequence) . '@example.com');
        $this->services->membershipService()->create($this->operatorActor(), $tenant->publicId, ['email' => $user->email, 'role' => $role]);
        return $user;
    }

    protected function operatorActor(): Actor
    {
        return $this->actorFor($this->operator('op' . (++$this->sequence) . '@example.com'));
    }

    protected function tenant(string $name = 'Acme'): Tenant
    {
        return $this->services->tenantService()->create(Actor::system(), ['name' => $name]);
    }

    /**
     * @param list<string> $scopes
     * @return array{secret: string, actor: Actor, id: string}
     */
    protected function key(Tenant $tenant, array $scopes = Scope::ALL, string $name = 'Server key'): array
    {
        $created = $this->services->apiKeyService()->create(Actor::system(), $tenant->publicId, ['name' => $name, 'scopes' => $scopes]);
        return [
            'secret' => $created['secret'],
            'actor' => $this->services->apiKeyAuthenticator()->authenticate($created['secret'], '10.0.0.2'),
            'id' => $created['key']->publicId,
        ];
    }

    /**
     * @param array<string, string> $params
     * @param array<string, mixed> $query
     * @param array<string, string> $headers
     */
    protected function call(Actor $actor, string $operationId, array $params = [], array $query = [], mixed $body = null, array $headers = []): ApiResult
    {
        return $this->services->api()->call($actor, $operationId, $params, $query, $body, $headers);
    }

    /** @param array<string, string> $headers */
    protected function http(string $method, string $path, ?string $secret = null, mixed $body = null, array $headers = [], array $query = []): Response
    {
        $h = array_change_key_case($headers);
        if ($secret !== null) {
            $h['authorization'] = 'Bearer ' . $secret;
        }
        $raw = '';
        if ($body !== null) {
            $raw = is_string($body) ? $body : json_encode($body, JSON_THROW_ON_ERROR);
            $h['content-type'] ??= 'application/json';
        }
        return $this->services->httpKernel()->handle(new Request($method, $path, 'req-' . bin2hex(random_bytes(4)), $h, $query, $raw, [], [], '10.0.0.3'));
    }

    /**
     * An API request as the admin UI's JavaScript makes it: the session cookie and the X-CSRF-Token header.
     *
     * @param array{token: string, csrf: string} $session
     * @param array<string, string> $headers
     * @param array<string, mixed> $query
     */
    protected function httpAs(array $session, string $method, string $path, mixed $body = null, array $headers = [], array $query = []): Response
    {
        $h = array_change_key_case($headers) + ['x-csrf-token' => $session['csrf']];
        $raw = '';
        if ($body !== null) {
            $raw = is_string($body) ? $body : json_encode($body, JSON_THROW_ON_ERROR);
            $h['content-type'] ??= 'application/json';
        }
        return $this->services->httpKernel()->handle(new Request($method, $path, 'req-' . bin2hex(random_bytes(4)), $h, $query, $raw, [SessionAuth::COOKIE => $session['token']], [], '10.0.0.4'));
    }

    /** Sign in a fresh operator and return its session. @return array{token: string, csrf: string, session_id: int} */
    protected function operatorSession(): array
    {
        return $this->signIn($this->operator('session-op' . (++$this->sequence) . '@example.com'));
    }

    /**
     * Sign a user in for real and return the cookie and CSRF token.
     *
     * @return array{token: string, csrf: string, session_id: int}
     */
    protected function signIn(User $user): array
    {
        return $this->signInWith($user->email, self::PASSWORD);
    }

    /** Sign in with an address and a password (an initial password, for one). @return array{token: string, csrf: string, session_id: int} */
    protected function signInWith(string $email, string $password): array
    {
        $result = $this->services->sessionAuth()->signIn($email, $password, '10.0.0.4', 'PHPUnit browser');
        return ['token' => $result['token'], 'csrf' => $this->services->sessionAuth()->csrfToken($result['token']), 'session_id' => $result['session']->id];
    }

    /**
     * A browser request with a session cookie; POST forms get the CSRF token unless $csrf is false.
     *
     * @param array{token: string, csrf: string} $session
     * @param array<string, mixed> $form
     * @param array<string, mixed> $query
     * @param array<string, string> $headers extra request headers (X-Mailkern-Modal: a form sent from a modal by app.js)
     * @param array<string, string> $cookies extra cookies the browser sends besides the session (mk_nav, #740)
     */
    protected function browser(array $session, string $method, string $path, array $form = [], array $query = [], bool $csrf = true, array $headers = [], array $cookies = []): Response
    {
        if ($method === 'POST' && $csrf) {
            $form['_csrf'] ??= $session['csrf'];
        }
        $response = $this->services->httpKernel()->handle(new Request($method, $path, 'ui-' . bin2hex(random_bytes(4)), array_change_key_case($headers) + ['user-agent' => 'PHPUnit browser', 'host' => 'mailkern.example'], $query, '', [SessionAuth::COOKIE => $session['token']] + $cookies, $form, '10.0.0.4'));
        if (str_contains($response->body, 'data-kebab')) {
            $this->assertRowMenusOutsideOverflow($response, "$method $path");
        }
        return $response;
    }

    /**
     * Every page with row menus, every time a UI test renders one: each menu sits in #kebab-layer at the end
     * of <body>, not inside an element with an overflow rule (a box with overflow-x: auto also clips
     * vertically, so a menu inside a short table is cut off and gives the card scrollbars), and every row
     * button points at its menu.
     */
    protected function assertRowMenusOutsideOverflow(Response $page, string $where = ''): void
    {
        $x = $this->dom($page);
        $menus = $x->query('//*[@data-kebab-menu]') ?: new \DOMNodeList();
        foreach ($menus as $menu) {
            \assert($menu instanceof \DOMElement);
            self::assertSame(0, $x->query('ancestor::*[contains(@class, "overflow") or contains(@style, "overflow")]', $menu)->length, "$where: the row menu {$menu->getAttribute('id')} is inside an element with an overflow rule, which clips it.");
            self::assertSame(1, $x->query('ancestor::*[@id="kebab-layer"]', $menu)->length, "$where: the row menu {$menu->getAttribute('id')} is not in #kebab-layer.");
        }
        foreach ($x->query('//*[@data-kebab-toggle]') ?: [] as $button) {
            \assert($button instanceof \DOMElement);
            $controls = $button->getAttribute('aria-controls');
            self::assertSame(1, $x->query("//*[@id='$controls'][@data-kebab-menu]")->length, "$where: the row button {$button->getAttribute('id')} has no menu.");
        }
        self::assertSame(0, $x->query('//*[@data-kebab]//*[@role="menuitem"]')->length, "$where: menu items inside a row; they belong in the row's menu in #kebab-layer.");
    }

    /**
     * Assert a body matches the schema of an operation's response for its status. Pass the response's raw JSON
     * text when it may hold an empty object: decoded to a PHP array, `{}` becomes `[]` and no longer matches.
     */
    protected function assertMatchesResponseSchema(string $operationId, int $status, array|string|null $body): void
    {
        $operation = $this->services->openApi()->operation($operationId);
        self::assertArrayHasKey((string) $status, $operation->responses, "$operationId does not describe status $status.");
        $schema = $operation->responses[(string) $status];
        if ($schema === null) {
            self::assertNull($body, "$operationId $status should have no body.");
            return;
        }
        $data = is_string($body) ? json_decode($body, false, 512, JSON_THROW_ON_ERROR) : json_decode(json_encode($body, JSON_THROW_ON_ERROR));
        $errors = (new SchemaValidator())->errors($data, $schema);
        self::assertSame([], $errors, "$operationId $status does not match its schema: " . json_encode($errors));
    }

    /** Insert a job of a tenant in a given state (the queue has no tenant jobs of its own yet). */
    protected function tenantJob(Tenant $tenant, string $state): void
    {
        $now = $this->db->now();
        $this->db->insert('jobs', [
            'public_id' => 'job_' . strtoupper(bin2hex(random_bytes(13))),
            'tenant_id' => $tenant->id,
            'type' => 'test.job',
            'payload' => '{}',
            'state' => $state,
            'available_at' => $now,
            'created_at' => $now,
            'updated_at' => $now,
        ]);
    }

    /** Assert that $fn is refused with this status and code; returns the refusal for further checks. */
    protected function assertRefused(callable $fn, int $status, string $code): Failure
    {
        try {
            $fn();
        } catch (Failure $f) {
            self::assertSame([$status, $code], [$f->status, $f->errorCode], $f->getMessage() . ' ' . json_encode($f->extra));
            return $f;
        }
        self::fail("Expected a refusal $status $code.");
    }

    /** Move the frozen clock on, so the next public id sorts after the previous one. */
    protected function tick(): void
    {
        $this->clock->advance('PT1S');
    }

    protected function dom(Response $response): \DOMXPath
    {
        $doc = new \DOMDocument();
        libxml_use_internal_errors(true);
        $doc->loadHTML('<?xml encoding="utf-8"?>' . $response->body);
        libxml_clear_errors();
        return new \DOMXPath($doc);
    }
}
