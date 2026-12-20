<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Auth\InitialPassword;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Ui\UiRoutes;

/**
 * Add member with a new address: the form in an in-app modal, the initial password shown once in the
 * modal's place (two copyable boxes and the invitation), the full-page path without scripting, the
 * invited state in the list, "New initial password", and the forced "Choose your password" page after the
 * first sign-in. The public page of the old set-password links is gone (#1552). No browser
 * dialog anywhere.
 */
final class AddMemberPagesTest extends AppTestCase
{
    private const array MODAL = ['X-Mailkern-Modal' => '1'];

    /** A request without a session, as a person opening a link sees it. */
    private function visitor(string $method, string $path, array $form = [], array $cookies = []): Response
    {
        return $this->services->httpKernel()->handle(new Request($method, $path, 'ui-' . bin2hex(random_bytes(4)), ['user-agent' => 'PHPUnit visitor'], [], '', $cookies, $form, '10.0.0.5'));
    }

    private static function assertNoBrowserDialog(Response $page): void
    {
        self::assertDoesNotMatchRegularExpression('/(?<![\w.$])(window\.)?(alert|confirm|prompt)\s*\(|onclick=|<script>/', $page->body);
    }

    public function testTheFormOpensInAModalAndTheInitialPasswordReplacesItOnce(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/members";

        // The button opens the form in a modal; its href stays for browsers without scripting.
        $list = $this->dom($this->browser($owner, 'GET', $base));
        $button = $list->query('//*[@data-header-actions]//a[@data-create]')->item(0);
        self::assertInstanceOf(\DOMElement::class, $button);
        self::assertSame(["$base/new", "$base/new?modal=1", 'Add member'], [$button->getAttribute('href'), $button->getAttribute('data-modal-url'), trim($button->textContent)]);
        self::assertSame(1, $list->query('//*[@data-list-region]//table[@data-resource="members"]')->length, 'the list sits in the region app.js refreshes');

        $fragment = $this->browser($owner, 'GET', "$base/new", query: ['modal' => '1']);
        self::assertSame(200, $fragment->status);
        self::assertNoBrowserDialog($fragment);
        self::assertStringNotContainsString('<html', $fragment->body, 'a modal\'s content, not a page');
        $f = $this->dom($fragment);
        self::assertSame(1, $f->query('//form[@data-modal-form][@data-validate][@method="post"][@action="' . $base . '"]')->length);
        self::assertSame(1, $f->query('//input[@name="name"][not(@required)]')->length, 'the name field is there and optional');
        self::assertStringContainsString('initial password', (string) $f->query('//*[@data-field="email"]')->item(0)?->textContent);
        self::assertSame(1, $f->query('//button[@data-modal-close]')->length);

        // A refusal comes back as the form with the error under the field, still a fragment.
        $invalid = $this->browser($owner, 'POST', $base, ['email' => 'nia@example.com', 'role' => 'member'], headers: self::MODAL);
        self::assertSame(422, $invalid->status);
        self::assertStringNotContainsString('<html', $invalid->body);
        self::assertStringContainsString('Enter the person', (string) $this->dom($invalid)->query('//*[@data-error-for="name"]')->item(0)?->textContent);
        self::assertSame('nia@example.com', $this->dom($invalid)->query('//input[@name="email"]/@value')->item(0)?->nodeValue, 'what was typed stays');

        $answer = $this->browser($owner, 'POST', $base, ['email' => 'nia@example.com', 'name' => 'Nia New', 'role' => 'member'], headers: self::MODAL);
        self::assertSame(200, $answer->status);
        self::assertNoBrowserDialog($answer);
        self::assertStringNotContainsString('<html', $answer->body, 'the modal\'s new content: the list behind is not sent again');
        $a = $this->dom($answer);
        self::assertSame('Member added: give them this', trim((string) $a->query('//h2')->item(0)?->textContent));
        self::assertSame(1, $a->query('//*[@data-initial-password][@data-refresh-list]')->length);
        self::assertSame('nia@example.com', trim((string) $a->query('//*[@id="initial-email"]')->item(0)?->textContent));
        $password = trim((string) $a->query('//*[@id="initial-password"]')->item(0)?->textContent);
        self::assertMatchesRegularExpression(InitialPassword::PATTERN, $password);
        self::assertTrue(password_verify($password, (string) $this->db->value("SELECT password_hash FROM users WHERE email = 'nia@example.com'")));
        self::assertStringContainsString('only time this password is shown', $answer->body);
        // Both copy actions and the invitation, whose address app.js replaces with the page's own origin.
        self::assertSame(['email', 'password', 'invitation'], $this->attributes($a, '//button[@data-copy]', 'data-copy-what'));
        self::assertSame(['#initial-email', '#initial-password', '#initial-invitation'], $this->attributes($a, '//button[@data-copy]', 'data-copy'));
        self::assertSame('Copy invitation text', trim((string) $a->query('//button[@data-copy="#initial-invitation"]')->item(0)?->textContent));
        $invitation = preg_replace('/\s+/', ' ', trim((string) $a->query('//*[@id="initial-invitation"]')->item(0)?->textContent));
        self::assertSame("Sign in at https://mailkern.example/sign-in with nia@example.com and $password. You will choose your own password the first time.", $invitation);
        self::assertSame(1, $a->query('//*[@id="initial-invitation"]//*[@data-origin]')->length);
        self::assertSame('I have copied it', trim((string) $a->query('//button[@data-modal-close]')->item(0)?->textContent));

        // The list afterwards: the invited state, the password nowhere, and the kebab action.
        $after = $this->browser($owner, 'GET', $base);
        self::assertStringNotContainsString($password, $after->body);
        $l = $this->dom($after);
        $id = (string) $this->db->value("SELECT m.public_id FROM memberships m JOIN users u ON u.id = m.user_id WHERE u.email = 'nia@example.com'");
        self::assertSame('Invited, has not chosen a password', trim((string) $l->query("//tr[@data-row='$id']//*[@data-note]")->item(0)?->textContent));
        self::assertSame(count($l->query('//table/thead/tr/th')), 5, 'no extra column for the state');
        self::assertSame(['Edit', 'New initial password', 'Delete'], $this->texts($l, "//*[@data-kebab-for='$id']//*[@role='menuitem']"));
        self::assertSame("$base/$id/initial-password", $l->query("//*[@data-kebab-for='$id']//*[@data-action='initial-password']/@data-modal-url")->item(0)?->nodeValue);

        // New initial password: confirmed in a modal, sent from it, answered in its place.
        $confirm = $this->browser($owner, 'GET', "$base/$id/initial-password");
        self::assertNoBrowserDialog($confirm);
        self::assertStringContainsString('Their earlier initial password stops working at once', $confirm->body);
        self::assertSame(1, $this->dom($confirm)->query('//form[@data-modal-form][@action="' . "$base/$id/initial-password" . '"]')->length);
        $again = $this->browser($owner, 'POST', "$base/$id/initial-password", headers: self::MODAL);
        self::assertSame(200, $again->status);
        self::assertStringNotContainsString('<html', $again->body);
        $g = $this->dom($again);
        self::assertSame('New initial password: give them this', trim((string) $g->query('//h2')->item(0)?->textContent));
        $newPassword = trim((string) $g->query('//*[@id="initial-password"]')->item(0)?->textContent);
        self::assertNotSame($password, $newPassword);
        self::assertMatchesRegularExpression(InitialPassword::PATTERN, $newPassword);
    }

    public function testWithoutScriptingTheWholePagePostsAndTheListComesBackWithTheSameModal(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $base = "/tenants/{$tenant->publicId}/members";

        $form = $this->dom($this->browser($owner, 'GET', "$base/new"));
        self::assertSame(1, $form->query('//form[@method="post"][@action="' . $base . '"][not(@data-modal-form)]')->length, 'the /new page posts the whole page');

        $page = $this->browser($owner, 'POST', $base, ['email' => 'nia@example.com', 'name' => 'Nia New', 'role' => 'member']);
        self::assertSame(200, $page->status);
        self::assertNoBrowserDialog($page);
        $x = $this->dom($page);
        self::assertSame(1, $x->query('//*[@data-initial-modal][@role="dialog"]//*[@data-initial-password]')->length);
        self::assertMatchesRegularExpression(InitialPassword::PATTERN, trim((string) $x->query('//*[@id="initial-password"]')->item(0)?->textContent));
        self::assertSame(1, $x->query('//table[@data-resource="members"]//td[contains(., "nia@example.com")]')->length, 'the new member is in the list behind');

        $id = (string) $this->db->value("SELECT m.public_id FROM memberships m JOIN users u ON u.id = m.user_id WHERE u.email = 'nia@example.com'");
        $again = $this->browser($owner, 'POST', "$base/$id/initial-password");
        self::assertSame(200, $again->status);
        self::assertSame(1, $this->dom($again)->query('//*[@data-initial-modal]//h2[contains(., "New initial password")]')->length);
    }

    public function testAnExistingAccountIsOnlyAttachedWithNoPasswordAndNoAction(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $this->plainUser('pat@example.com');
        $this->plainUser('sam@example.com');
        $base = "/tenants/{$tenant->publicId}/members";

        $modal = $this->browser($owner, 'POST', $base, ['email' => 'pat@example.com', 'name' => 'Not Pat', 'role' => 'viewer'], headers: self::MODAL);
        self::assertSame(200, $modal->status);
        $m = $this->dom($modal);
        self::assertSame(1, $m->query('//*[@data-member-added][@data-refresh-list]')->length);
        self::assertStringContainsString('pat@example.com reaches this tenant now as viewer', preg_replace('/\s+/', ' ', $modal->body));
        self::assertSame(0, $m->query('//*[@id="initial-password"]')->length, 'no password, no detail about the account');

        $added = $this->browser($owner, 'POST', $base, ['email' => 'sam@example.com', 'role' => 'viewer']);
        self::assertSame(303, $added->status, 'without scripting: added, back to the list');

        $l = $this->dom($this->browser($owner, 'GET', $base));
        $id = (string) $this->db->value("SELECT m.public_id FROM memberships m JOIN users u ON u.id = m.user_id WHERE u.email = 'pat@example.com'");
        self::assertSame(0, $l->query("//tr[@data-row='$id']//*[@data-note]")->length);
        self::assertSame(['Edit', 'Delete'], $this->texts($l, "//*[@data-kebab-for='$id']//*[@role='menuitem']"));
        $refused = $this->browser($owner, 'POST', "$base/$id/initial-password", headers: self::MODAL);
        self::assertSame(409, $refused->status);
        self::assertStringContainsString('can only be made for an account that was created for this tenant', $refused->body);
        self::assertSame(303, $this->browser($owner, 'POST', "$base/$id/initial-password")->status, 'without scripting: back to the list with the reason');
    }

    public function testTheFirstSignInHoldsThePersonOnChooseYourPasswordUntilItIsDone(): void
    {
        $tenant = $this->tenant('Acme');
        $added = $this->services->membershipService()->add($this->operatorActor(), $tenant->publicId, ['email' => 'nia@example.com', 'name' => 'Nia New', 'role' => 'owner']);
        $initial = (string) $added->initialPassword;
        $nia = $this->signInWith('nia@example.com', $initial);

        // Nothing else is reachable: every page leads to Choose your password.
        foreach (['/', '/profile', "/tenants/{$tenant->publicId}/members", "/tenants/{$tenant->publicId}/api-keys", '/profile/sessions'] as $path) {
            $held = $this->browser($nia, 'GET', $path);
            self::assertSame([303, UiRoutes::CHOOSE_PASSWORD], [$held->status, $held->headers['Location'] ?? null], $path);
        }
        self::assertSame(303, $this->browser($nia, 'POST', "/tenants/{$tenant->publicId}/members", ['email' => 'x@example.com', 'name' => 'X'])->status);
        self::assertNull($this->services->userRepository()->liveByEmail('x@example.com'), 'a held session changes nothing');

        $page = $this->browser($nia, 'GET', UiRoutes::CHOOSE_PASSWORD);
        self::assertSame(200, $page->status);
        self::assertNoBrowserDialog($page);
        $x = $this->dom($page);
        self::assertSame('Choose your password', trim((string) $x->query('//h1')->item(0)?->textContent));
        self::assertStringContainsString('You signed in with the initial password you were given', (string) $x->query('//*[@data-intro]')->item(0)?->textContent);
        self::assertSame(1, $x->query('//form[@data-set-password][@action="' . UiRoutes::CHOOSE_PASSWORD . '"]//input[@name="password"][@autocomplete="new-password"]')->length);
        self::assertSame(1, $x->query('//form[@action="/sign-out"]')->length, 'signing out stays possible');
        self::assertSame(0, $x->query('//nav//a[contains(@href, "/tenants")]')->length, 'no navigation to anything else');

        $same = $this->browser($nia, 'POST', UiRoutes::CHOOSE_PASSWORD, ['password' => $initial]);
        self::assertSame(422, $same->status);
        self::assertStringContainsString('not the one you were given', (string) $this->dom($same)->query('//*[@data-error-for="password"]')->item(0)?->textContent);
        $short = $this->browser($nia, 'POST', UiRoutes::CHOOSE_PASSWORD, ['password' => 'short']);
        self::assertSame(422, $short->status);
        self::assertStringContainsString('at least 12 characters', (string) $this->dom($short)->query('//*[@data-error-for="password"]')->item(0)?->textContent);
        self::assertSame(403, $this->browser($nia, 'POST', UiRoutes::CHOOSE_PASSWORD, ['password' => 'a fine new password'], csrf: false)->status, 'the form needs the session\'s CSRF token');

        $done = $this->browser($nia, 'POST', UiRoutes::CHOOSE_PASSWORD, ['password' => 'a fine new password']);
        self::assertSame([303, '/'], [$done->status, $done->headers['Location'] ?? null]);
        self::assertSame(200, $this->browser($nia, 'GET', "/tenants/{$tenant->publicId}/members")->status, 'the same session goes on');
        self::assertSame([303, '/'], [$this->browser($nia, 'GET', UiRoutes::CHOOSE_PASSWORD)->status, $this->browser($nia, 'GET', UiRoutes::CHOOSE_PASSWORD)->headers['Location'] ?? null], 'nothing more to choose');
        $this->assertRefused(fn () => $this->services->sessionAuth()->signIn('nia@example.com', $initial, '10.0.0.4', 'test'), 422, 'validation_failed');
    }

    /** #1552: the public set-password page is gone; its address answers like any page that does not exist. */
    public function testTheSetPasswordPageIsGone(): void
    {
        foreach (['/set-password/' . str_repeat('A', 43), '/set-password/short'] as $path) {
            $page = $this->visitor('GET', $path);
            self::assertSame(404, $page->status, $path);
            self::assertStringNotContainsString('Choose your password', $page->body);
            $post = $this->visitor('POST', $path, ['password' => 'a fine new password']);
            self::assertGreaterThanOrEqual(400, $post->status, $path);
            self::assertSame([], $post->cookies, 'nobody is signed in');
        }
    }

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        $out = [];
        foreach ($x->query($query) as $node) {
            $out[] = trim((string) $node->textContent);
        }
        return $out;
    }

    /** @return list<string> */
    private function attributes(\DOMXPath $x, string $query, string $attribute): array
    {
        $out = [];
        foreach ($x->query($query) as $node) {
            \assert($node instanceof \DOMElement);
            $out[] = $node->getAttribute($attribute);
        }
        return $out;
    }
}
