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

    /**
     * #1447: the webmail's sign-in look. The form comes first (address, password, Sign in), the heading names it, the
     * drawn picture is hidden from screen readers, the foot names the host, no shell is drawn, and nothing in the page
     * has an inline style (the CSP allows none).
     */
    public function testTheSignInPageHasTheWebmailLookWithTheFormFirst(): void
    {
        $page = $this->services->httpKernel()->handle(new Request('GET', '/sign-in', 'r', ['host' => 'admin.example.com']));
        self::assertSame(200, $page->status);
        $x = $this->dom($page);
        self::assertSame('Sign in · Mailkern', trim((string) $x->query('//title')->item(0)?->textContent));
        self::assertSame('Sign in to Mailkern', trim((string) $x->query('//form[@aria-labelledby="signin-title"]//h1[@id="signin-title"]')->item(0)?->textContent));
        self::assertSame(['logo', 'email', 'password', 'button'], array_map(
            static fn (\DOMElement $e): string => match ($e->tagName) { 'button' => 'button', 'a' => 'logo', default => $e->getAttribute('name') },
            iterator_to_array($x->query('//main[@data-sign-in-page]//*[self::input[not(@type="hidden")] or self::button or self::a]')),
        ), 'Past the logo (#1440), the keyboard goes through the address, the password and Sign in, and nothing else.');
        self::assertSame(1, $x->query('//main//header[@data-brand]/a[@aria-label="Mailkern"]/*[@data-logo]')->length, 'The shared logo partial, not a copy of the mark.');
        self::assertSame(['username', 'current-password'], [$x->query('//input[@name="email"]/@autocomplete')->item(0)?->nodeValue, $x->query('//input[@name="password"]/@autocomplete')->item(0)?->nodeValue]);
        self::assertSame(1, $x->query('//input[@name="email"][@autofocus]')->length, 'The focus starts in the address.');
        self::assertSame('true', $x->query('//div[@data-sign-in-picture]/@aria-hidden')->item(0)?->nodeValue);
        self::assertSame(1, $x->query('//main/section[1]//form/following::div[@data-sign-in-picture]')->length, 'The picture comes after the form in the page order.');
        self::assertSame('true', $x->query('//header[@data-brand]//*[@data-logo-mark]/@aria-hidden')->item(0)?->nodeValue);
        self::assertSame('admin.example.com', trim((string) $x->query('//*[@data-sign-in-host]')->item(0)?->textContent));
        self::assertSame(0, $x->query('//*[@style] | //style | //aside | //header[not(@data-brand)] | //*[@id="account-menu"]')->length, 'No shell, only the brand\'s own header.');
        self::assertSame(0, $x->query('//*[@role="alert"] | //*[@aria-invalid]')->length, 'An empty form has no message.');

        $odd = $this->services->httpKernel()->handle(new Request('GET', '/sign-in', 'r', ['host' => 'x"><script>']));
        self::assertSame(0, $this->dom($odd)->query('//*[@data-sign-in-host]')->length, 'A host that is not a plain name is not shown.');
    }

    /** #1447: each state of the sign-in, in the words the server has and the roles the plan asks for. */
    public function testEachSignInStateIsAnnouncedAndOnlyAWrongPasswordMarksTheField(): void
    {
        $out = $this->dom($this->services->httpKernel()->handle(new Request('GET', '/sign-in', 'r', [], ['signed_out' => '1'])));
        self::assertSame('You are signed out.', trim((string) $out->query('//*[@role="status"][@data-signed-out]')->item(0)?->textContent));

        $this->operator();
        [$nonce, $csrf] = $this->openSignIn();
        $wrong = $this->dom($this->postSignIn($nonce, ['_csrf' => $csrf, 'email' => 'operator@example.com', 'password' => 'not the password']));
        self::assertSame('signin-error', $wrong->query('//*[@role="alert"][@data-form-error]/@id')->item(0)?->nodeValue);
        self::assertSame('signin-error', $wrong->query('//input[@name="password"][@aria-invalid="true"]/@aria-describedby')->item(0)?->nodeValue, 'The password is marked and points at the message.');
        self::assertSame(0, $wrong->query('//input[@name="password"]/@value')->length, 'The password is not sent back.');
        self::assertSame(1, $wrong->query('//input[@name="password"][@autofocus]')->length, 'The address is kept, so the focus goes to the password.');

        $expired = $this->dom($this->postSignIn($nonce, ['_csrf' => 'stale', 'email' => 'operator@example.com', 'password' => 'x']));
        self::assertSame(1, $expired->query('//*[@role="alert"][contains(., "The sign-in form expired")]')->length);
        self::assertSame(0, $expired->query('//*[@aria-invalid]')->length);

        for ($i = 1; $i < SessionAuth::MAX_FAILURES; $i++) {
            $this->postSignIn($nonce, ['_csrf' => $csrf, 'email' => 'operator@example.com', 'password' => 'not the password']);
        }
        $locked = $this->postSignIn($nonce, ['_csrf' => $csrf, 'email' => 'operator@example.com', 'password' => self::PASSWORD]);
        self::assertSame(429, $locked->status);
        $x = $this->dom($locked);
        self::assertSame('Too many failed sign-ins. Wait 15 minutes and try again.', trim((string) $x->query('//*[@role="alert"]')->item(0)?->textContent));
        self::assertSame(0, $x->query('//*[@aria-invalid]')->length);

        // Signing in: app.js marks the form busy, and the button's busy words and spinner are there for it.
        self::assertSame(['Sign in', 'Signing in…'], array_map(static fn (\DOMNode $n): string => trim((string) $n->textContent), iterator_to_array($x->query('//button[@data-sign-in-button]/span[not(@aria-hidden)]'))));
        self::assertSame(1, $x->query('//button[@data-sign-in-button]/span[@class="si-spin"][@aria-hidden="true"]')->length);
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
