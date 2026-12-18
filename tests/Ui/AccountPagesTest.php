<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Support\AppTestCase;

/** Your profile, your sessions, a user's sessions for operators, the audit log, and what non-operators see. */
final class AccountPagesTest extends AppTestCase
{
    public function testAPersonEditsTheirNameAndTheme(): void
    {
        $person = $this->plainUser();
        $session = $this->signIn($person);
        $page = $this->dom($this->browser($session, 'GET', '/profile'));
        self::assertSame('Pat Person', $page->query('//input[@name="name"]/@value')->item(0)?->nodeValue);

        $invalid = $this->browser($session, 'POST', '/profile', ['name' => '', 'theme' => 'dark']);
        self::assertSame(422, $invalid->status);
        self::assertNotSame('', trim((string) $this->dom($invalid)->query('//*[@data-error-for="name"]')->item(0)?->textContent));

        self::assertSame(303, $this->browser($session, 'POST', '/profile', ['name' => 'Pat Renamed', 'theme' => 'dark'])->status);
        $after = $this->browser($session, 'GET', '/profile');
        self::assertStringContainsString('data-theme="dark"', $after->body);
        self::assertStringContainsString('Profile saved.', $after->body);
    }

    public function testAPasswordChangeNeedsTheCurrentPasswordAndSignsOutOtherSessions(): void
    {
        $person = $this->plainUser();
        $session = $this->signIn($person);
        $other = $this->signIn($person);

        $wrong = $this->browser($session, 'POST', '/profile/password', ['current_password' => 'nope', 'password' => 'a brand new secret']);
        self::assertSame(422, $wrong->status);
        self::assertSame('The current password is not right.', trim((string) $this->dom($wrong)->query('//*[@data-error-for="current_password"]')->item(0)?->textContent));

        // Work item #707 (QA reports 13 and 14): the new password differs from the current one, the current
        // password field is filled as a current password, and the new one has its strength hint.
        $same = $this->browser($session, 'POST', '/profile/password', ['current_password' => self::PASSWORD, 'password' => self::PASSWORD]);
        self::assertSame(422, $same->status);
        $x = $this->dom($same);
        self::assertSame('The new password must be different from the current one.', trim((string) $x->query('//*[@data-error-for="password"]')->item(0)?->textContent));
        self::assertSame('current-password', $x->query('//input[@name="current_password"]/@autocomplete')->item(0)?->nodeValue);
        self::assertSame('new-password', $x->query('//input[@name="password"]/@autocomplete')->item(0)?->nodeValue);
        self::assertSame(1, $x->query('//input[@name="password"][@data-password-strength]')->length);
        self::assertSame(1, $x->query('//*[@id="h-password"][@data-password-hint]')->length);
        $weak = $this->browser($session, 'POST', '/profile/password', ['current_password' => self::PASSWORD, 'password' => 'pat person pat person']);
        self::assertStringContainsString('cannot be the name', trim((string) $this->dom($weak)->query('//*[@data-error-for="password"]')->item(0)?->textContent));

        self::assertSame(303, $this->browser($session, 'POST', '/profile/password', ['current_password' => self::PASSWORD, 'password' => 'a brand new secret'])->status);
        self::assertSame(200, $this->browser($session, 'GET', '/profile')->status, 'This session stays signed in.');
        self::assertSame('/sign-in', $this->browser($other, 'GET', '/profile')->headers['Location']);
    }

    public function testSessionsAreSignedOutFromTheKebabThroughAModal(): void
    {
        $person = $this->plainUser();
        $session = $this->signIn($person);
        $other = $this->signIn($person);
        $page = $this->browser($session, 'GET', '/profile/sessions');
        $x = $this->dom($page);
        self::assertSame(2, $x->query('//tr[@data-row]')->length);
        self::assertSame(1, $x->query('//*[contains(@class, "badge-blue")][normalize-space()="This session"]')->length);
        self::assertSame(0, $x->query('//*[@data-modal-url][not(ancestor::*[@data-kebab-menu])]')->length);

        $otherId = (string) $this->db->value('SELECT public_id FROM sessions WHERE id = ?', [$other['session_id']]);
        $modal = $this->dom($this->browser($session, 'GET', "/profile/sessions/$otherId/revoke"));
        self::assertSame('Sign out this session?', trim((string) $modal->query('//h2')->item(0)?->textContent));

        self::assertSame('/profile/sessions', $this->browser($session, 'POST', "/profile/sessions/$otherId/revoke")->headers['Location']);
        self::assertNull($this->services->sessionAuth()->resolve($other['token']));

        $ownId = (string) $this->db->value('SELECT public_id FROM sessions WHERE id = ?', [$session['session_id']]);
        self::assertSame('/sign-in', $this->browser($session, 'POST', "/profile/sessions/$ownId/revoke")->headers['Location'], 'Signing out your own session signs you out.');
    }

    public function testOperatorsSeeAndSignOutAUsersSessions(): void
    {
        $op = $this->signIn($this->operator());
        $person = $this->plainUser();
        $theirs = $this->signIn($person);
        $page = $this->browser($op, 'GET', "/users/{$person->publicId}/sessions");
        self::assertSame(200, $page->status);
        self::assertStringContainsString('Sessions of person@example.com', $page->body);
        $id = (string) $this->db->value('SELECT public_id FROM sessions WHERE id = ?', [$theirs['session_id']]);
        $this->browser($op, 'POST', "/users/{$person->publicId}/sessions/$id/revoke");
        self::assertNull($this->services->sessionAuth()->resolve($theirs['token']));
    }

    public function testTheAuditLogListsChangesAndHasNoActions(): void
    {
        $op = $this->signIn($this->operator());
        $this->tenant('Logged');
        $page = $this->browser($op, 'GET', '/audit');
        self::assertSame(200, $page->status);
        $x = $this->dom($page);
        self::assertContains('tenant.created', array_map(static fn (\DOMNode $n): string => trim((string) $n->textContent), iterator_to_array($x->query('//tr[@data-row]//code'))));
        self::assertSame(0, $x->query('//*[@data-kebab] | //main//form[@method="post"]')->length, 'The audit log is read-only.');
    }

    public function testPeopleWhoAreNotOperatorsSeeOnlyTheirOwnPages(): void
    {
        $session = $this->signIn($this->plainUser());
        $nav = $this->dom($this->browser($session, 'GET', '/profile'));
        self::assertSame(0, $nav->query('//*[@data-nav-platform] | //*[@data-tenant-tabs] | //*[@data-account-platform]')->length, 'No tenant and not an operator: no platform menu and no tenant sections.');
        self::assertSame(['/profile', '/profile/sessions'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($nav->query('//aside//nav[@data-nav-account]/a/@href'))), 'Their own pages fill the left menu (work item #742).');
        $labels = array_map(static fn (\DOMNode $n): string => trim((string) $n->textContent), iterator_to_array($nav->query('//*[@data-account-menu]//a')));
        self::assertSame(['Your profile', 'Sessions'], $labels, 'Their own pages are in the account menu (work item #719).');
        foreach (['/tenants', '/users', '/audit', '/tenants/new'] as $path) {
            $page = $this->browser($session, 'GET', $path);
            if ($path === '/tenants/new') {
                $refused = $this->browser($session, 'POST', '/tenants', ['name' => 'Sneaky']);
                self::assertSame(403, $refused->status);
                continue;
            }
            self::assertSame(403, $page->status, $path);
            self::assertStringContainsString('Not allowed', $page->body);
        }
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenants'));
    }
}
