<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Auth\SessionAuth;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Ui\UiRoutes;

/** Signing in and out of the admin UI, with the sign-in form's own CSRF token. */
final class SignInTest extends AppTestCase
{
    public function testAPersonSignsInWithTheFormAndGetsASecureSessionCookie(): void
    {
        $this->operator();
        [$nonce, $csrf] = $this->openSignIn();
        $response = $this->postSignIn($nonce, ['_csrf' => $csrf, 'email' => 'operator@example.com', 'password' => self::PASSWORD]);
        self::assertSame(303, $response->status);
        self::assertSame('/', $response->headers['Location']);
        $cookie = $this->cookie($response, SessionAuth::COOKIE);
        self::assertNotNull($cookie);
        self::assertStringContainsString('HttpOnly', $cookie['raw']);
        self::assertStringContainsString('SameSite=Lax', $cookie['raw']);
        self::assertNotNull($this->services->sessionAuth()->resolve($cookie['value']));

        $home = $this->services->httpKernel()->handle(new Request('GET', '/', 'r', [], [], '', [SessionAuth::COOKIE => $cookie['value']]));
        self::assertSame('/dashboard', $home->headers['Location'], 'Operators land on the platform dashboard (work item #719).');
    }

    public function testAPersonWhoIsNotAnOperatorLandsOnTheirProfile(): void
    {
        $session = $this->signIn($this->plainUser());
        self::assertSame('/profile', $this->browser($session, 'GET', '/')->headers['Location']);
    }

    public function testTheSignInFormRefusesAMissingTokenAndWrongCredentials(): void
    {
        $this->operator();
        [$nonce, $csrf] = $this->openSignIn();
        $expired = $this->postSignIn($nonce, ['_csrf' => 'stale', 'email' => 'operator@example.com', 'password' => self::PASSWORD]);
        self::assertSame(403, $expired->status);
        self::assertStringContainsString('The sign-in form expired', $expired->body);
        self::assertNull($this->cookie($expired, SessionAuth::COOKIE));
        self::assertSame(403, $this->postSignIn('', ['_csrf' => $csrf, 'email' => 'operator@example.com', 'password' => self::PASSWORD])->status);

        $wrong = $this->postSignIn($nonce, ['_csrf' => $csrf, 'email' => 'operator@example.com', 'password' => 'not the password']);
        self::assertSame(422, $wrong->status);
        $alert = $this->dom($wrong)->query('//*[@data-form-error]');
        self::assertSame('The e-mail address or the password is not right.', trim((string) $alert->item(0)?->textContent));
        self::assertSame('operator@example.com', $this->dom($wrong)->query('//input[@name="email"]/@value')->item(0)?->nodeValue, 'The address stays filled in.');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM sessions'));
    }

    public function testPagesNeedASessionAndSignOutEndsIt(): void
    {
        $guest = $this->services->httpKernel()->handle(new Request('GET', '/tenants', 'r'));
        self::assertSame([303, '/sign-in'], [$guest->status, $guest->headers['Location']]);

        $session = $this->signIn($this->operator());
        $out = $this->browser($session, 'POST', '/sign-out');
        self::assertSame([303, '/sign-in?signed_out=1'], [$out->status, $out->headers['Location']]);
        self::assertStringContainsString('Max-Age=0', (string) $this->cookie($out, SessionAuth::COOKIE)['raw']);
        self::assertSame('/sign-in', $this->browser($session, 'GET', '/tenants')->headers['Location']);
    }

    public function testASignedInPersonOpeningSignInGoesHome(): void
    {
        $session = $this->signIn($this->operator());
        $response = $this->services->httpKernel()->handle(new Request('GET', '/sign-in', 'r', [], [], '', [SessionAuth::COOKIE => $session['token']]));
        self::assertSame([303, '/'], [$response->status, $response->headers['Location']]);
    }

    /** @return array{0: string, 1: string} the sign-in cookie's nonce and the form's CSRF token */
    private function openSignIn(): array
    {
        $page = $this->services->httpKernel()->handle(new Request('GET', '/sign-in', 'r'));
        self::assertSame(200, $page->status);
        $nonce = $this->cookie($page, UiRoutes::SIGN_IN_COOKIE);
        self::assertNotNull($nonce);
        self::assertStringContainsString('SameSite=Strict', $nonce['raw']);
        $csrf = (string) $this->dom($page)->query('//form[@action="/sign-in"]//input[@name="_csrf"]/@value')->item(0)?->nodeValue;
        self::assertNotSame('', $csrf);
        return [$nonce['value'], $csrf];
    }

    /** @param array<string, string> $form */
    private function postSignIn(string $nonce, array $form): Response
    {
        return $this->services->httpKernel()->handle(new Request('POST', '/sign-in', 'r', ['user-agent' => 'PHPUnit'], [], '', $nonce === '' ? [] : [UiRoutes::SIGN_IN_COOKIE => $nonce], $form, '10.9.9.9'));
    }

    /** @return array{value: string, raw: string}|null */
    private function cookie(Response $response, string $name): ?array
    {
        foreach ($response->cookies as $raw) {
            if (str_starts_with($raw, $name . '=')) {
                return ['value' => explode(';', substr($raw, strlen($name) + 1), 2)[0], 'raw' => $raw];
            }
        }
        return null;
    }
}
