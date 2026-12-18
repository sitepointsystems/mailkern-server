<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Auth\InitialPassword;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The Users page (work item #334): creating a user shows its initial password once with copy buttons, an
 * invitation and "Check sign-in"; the row menu has "New initial password" and, for people who are not
 * operators, "View as", each confirmed in a modal.
 */
final class UserPagesTest extends AppTestCase
{
    public function testCreatingAUserShowsThePasswordOnceAndCheckSignInOpensTheViewAs(): void
    {
        $op = $this->signIn($this->operator('olivia@example.com'));
        $form = $this->dom($this->browser($op, 'GET', '/users/new'));
        self::assertSame(0, $form->query('//input[@name="password"]')->length);

        $created = $this->browser($op, 'POST', '/users', ['email' => 'mailkern-nia@example.com', 'name' => 'Nia New']);
        self::assertSame(200, $created->status, $created->body);
        $x = $this->dom($created);
        $password = trim((string) $x->query('//*[@data-initial-value]')->item(0)?->textContent);
        self::assertMatchesRegularExpression(InitialPassword::PATTERN, $password);
        self::assertSame('mailkern-nia@example.com', trim((string) $x->query('//*[@data-initial-email]')->item(0)?->textContent));
        self::assertSame(3, $x->query('//*[@data-initial-password]//button[@data-copy]')->length, 'copy the address, the password, the invitation');
        self::assertStringContainsString('/sign-in with mailkern-nia@example.com and ' . $password, preg_replace('/\s+/', ' ', (string) $x->query('//*[@data-invitation]')->item(0)?->textContent) ?? '');

        // "Check sign-in": view as the new user, starting where they start.
        $user = $this->services->userRepository()->liveByEmail('mailkern-nia@example.com');
        self::assertNotNull($user);
        $check = $x->query('//form[@data-check-sign-in]')->item(0);
        self::assertInstanceOf(\DOMElement::class, $check);
        self::assertSame("/users/{$user->publicId}/view-as", $check->getAttribute('action'));
        $start = $this->browser($op, 'POST', $check->getAttribute('action'));
        self::assertStringStartsWith('/view-as/', (string) $start->headers['Location']);
        $opened = $this->browser($op, 'GET', (string) $start->headers['Location']);
        self::assertSame('/choose-password', $opened->headers['Location']);

        // Never shown again.
        self::assertStringNotContainsString($password, $this->browser($op, 'GET', '/users')->body);
        self::assertStringNotContainsString($password, $this->browser($op, 'GET', '/audit')->body);
    }

    public function testTheRowMenuOffersANewInitialPasswordAndViewAs(): void
    {
        $op = $this->signIn($this->operator('olivia@example.com'));
        $person = $this->plainUser('mailkern-person@example.com');
        $other = $this->operator('oscar@example.com');

        $list = $this->dom($this->browser($op, 'GET', '/users'));
        $items = static fn (string $id): array => array_map(static fn (\DOMNode $n): string => trim((string) $n->textContent), iterator_to_array($list->query("//*[@data-kebab-for='$id']//*[@role='menuitem']") ?: []));
        self::assertContains('View as', $items($person->publicId));
        self::assertContains('New initial password', $items($person->publicId));
        self::assertNotContains('View as', $items($other->publicId), 'nobody views as an operator');

        $confirm = $this->dom($this->browser($op, 'GET', "/users/{$person->publicId}/view-as"));
        self::assertSame("/users/{$person->publicId}/view-as", $confirm->query('//form')->item(0)?->attributes?->getNamedItem('action')?->nodeValue);
        self::assertStringContainsString('no message can be sent', (string) $confirm->query('//p')->item(0)?->textContent);
        self::assertSame(1, $this->dom($this->browser($op, 'GET', "/users/{$other->publicId}/view-as"))->query('//*[@role="alert"]')->length);

        $made = $this->browser($op, 'POST', "/users/{$person->publicId}/initial-password", [], [], true, ['X-Mailkern-Modal' => '1']);
        self::assertSame(200, $made->status, $made->body);
        $shown = $this->dom($made);
        self::assertSame('New initial password: give them this', trim((string) $shown->query('//*[@id="initial-title"]')->item(0)?->textContent));
        $password = trim((string) $shown->query('//*[@data-initial-value]')->item(0)?->textContent);
        self::assertTrue($this->services->sessionAuth()->signIn('mailkern-person@example.com', $password, '10.0.0.9', 't')['user']->mustChangePassword);

        // The operator's own account is changed on the profile.
        $self = $this->services->userRepository()->liveByEmail('olivia@example.com');
        $refused = $this->browser($op, 'POST', "/users/{$self?->publicId}/initial-password", [], [], true, ['X-Mailkern-Modal' => '1']);
        self::assertSame(409, $refused->status);
    }
}
