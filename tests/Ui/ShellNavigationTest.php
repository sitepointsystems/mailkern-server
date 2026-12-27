<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Auth\SessionAuth;
use Mailkern\Http\Response;
use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Ui\Pages;

/**
 * The shell of work items #719 and #742: "/" leads to a dashboard; the left menu is the one primary menu of where
 * the person is (the platform's on a platform page, the tenant's sections on a tenant page); an operator inside a
 * tenant finds the platform menu as a section of the account menu; the tenant switcher (an operator's search and
 * recent tenants, a member's tenants) is in the header; per role and per page type.
 */
final class ShellNavigationTest extends AppTestCase
{
    private const array PLATFORM = ['Dashboard', 'Tenants', 'Users', 'Usage', 'Audit log', 'Feedback events', 'Domain icons', 'AI assist', 'Platform mail trace', 'Backups', 'Forwarding domains', 'Linked accounts'];

    public function testHomeLeadsEachRoleToADashboard(): void
    {
        $acme = $this->tenant('Acme');
        $owner = $this->signIn($this->member($acme, 'owner', 'owner@example.com'));
        $viewer = $this->signIn($this->member($acme, 'viewer', 'viewer@example.com'));
        $nobody = $this->signIn($this->plainUser('nobody@example.com'));
        $op = $this->operatorSession();

        self::assertSame('/dashboard', $this->browser($op, 'GET', '/')->headers['Location']);
        self::assertSame("/tenants/{$acme->publicId}", $this->browser($owner, 'GET', '/')->headers['Location']);
        self::assertSame("/tenants/{$acme->publicId}", $this->browser($viewer, 'GET', '/')->headers['Location']);
        self::assertSame('/profile', $this->browser($nobody, 'GET', '/')->headers['Location'], 'No tenant: the profile, which says how to get one.');

        // The platform dashboard is for operators; a member who types it lands on their own.
        $platform = $this->browser($op, 'GET', '/dashboard');
        self::assertSame(200, $platform->status, $platform->body);
        $x = $this->dom($platform);
        self::assertSame(['attention', 'tenants', 'sending', 'limits', 'health', 'feedback', 'scanner'], $this->values($x, '//*[@data-dashboard="platform"]/*/@data-tile'));
        self::assertSame(['Dashboard'], $this->texts($x, '//nav[@aria-label="Main"]//a[@aria-current="page"]'));
        self::assertSame(1, $x->query('//form[@data-dashboard-search][@action="/tenants"]//input[@name="q"]')->length);
        self::assertSame([303, '/'], [$this->browser($owner, 'GET', '/dashboard')->status, $this->browser($owner, 'GET', '/dashboard')->headers['Location']]);
    }

    public function testATenantsNameOpensItsDashboardWithItsSectionsInTheSidebar(): void
    {
        $acme = $this->tenant('Acme');
        $other = $this->tenant('Other Co');
        $viewer = $this->signIn($this->member($acme, 'viewer', 'viewer@example.com'));

        $page = $this->browser($viewer, 'GET', "/tenants/{$acme->publicId}");
        self::assertSame(200, $page->status, $page->body);
        $x = $this->dom($page);
        self::assertSame(['Dashboard'], $this->texts($x, '//h1'));
        self::assertSame(['Dashboard'], $this->texts($x, '//aside//*[@data-tenant-tabs]/a[@aria-current="page"]'), 'The tenant\'s sections are in the sidebar, the dashboard marked.');
        self::assertSame('Acme', trim((string) $x->query('//*[@data-tenant-heading]')->item(0)?->textContent));
        self::assertSame(0, $x->query('//main//*[@data-tenant-tabs]')->length, 'The tab bar across the page is gone.');
        self::assertSame('Acme', trim((string) $x->query('//header//*[@data-header-tenant]')->item(0)?->textContent), 'The tenant is named in the header at all times.');
        self::assertContains('sending', $this->values($x, '//*[@data-dashboard="tenant"]/*/@data-tile'));
        self::assertSame(0, $x->query('//main//form[@method="post"]')->length, 'A dashboard is read-only.');

        // A member of one tenant: its name in the header opens its dashboard, and there is no switcher panel.
        self::assertSame("/tenants/{$acme->publicId}", $x->query('//header//a[@data-header-tenant]/@href')->item(0)?->nodeValue);
        self::assertSame(0, $x->query('//*[@data-tenant-panel] | //*[@data-tenant-button]')->length);
        self::assertSame(0, $x->query('//*[@data-nav-platform] | //*[@data-account-platform]')->length);

        // Another tenant's dashboard does not exist for them.
        $theirs = $this->browser($viewer, 'GET', "/tenants/{$other->publicId}");
        self::assertSame(404, $theirs->status);
        self::assertStringNotContainsString('Other Co', $theirs->body);

        // Every other section of the tenant keeps its own entry marked.
        $keys = $this->dom($this->browser($viewer, 'GET', "/tenants/{$acme->publicId}/api-keys"));
        self::assertSame(['API keys'], $this->texts($keys, '//*[@data-tenant-tabs]/a[@aria-current="page"]'));
    }

    public function testAnOperatorOnAPlatformPageHasThePlatformMenuOnTheLeftAndTheSwitcherInTheHeader(): void
    {
        $this->tenant('Acme');
        $op = $this->operatorSession();

        $first = $this->dom($this->browser($op, 'GET', '/dashboard'));
        self::assertSame(self::PLATFORM, $this->texts($first, '//aside//nav[@data-nav-platform]/a'));
        self::assertSame(0, $first->query('//aside//*[@data-tenant-tabs]')->length, 'No tenant: no tenant sections.');
        self::assertSame(0, $first->query('//aside//form | //aside//*[@data-tenant-switcher]')->length, 'The search and the recent tenants left the sidebar.');
        self::assertSame(0, $first->query('//*[@data-account-platform]')->length, 'Not repeated in the account menu on a platform page.');
        self::assertSame(['Your profile', 'Sessions', 'Light', 'Dark', 'Same as the system', 'Sign out'], $this->texts($first, '//*[@id="account-menu"]//*[@role="menuitem" or @role="menuitemradio"]'));

        // The header's switcher: a button that opens its panel, which holds the search and an empty recent list.
        $button = $first->query('//header//button[@data-tenant-button]')->item(0);
        self::assertInstanceOf(\DOMElement::class, $button);
        self::assertSame(['dialog', 'false', 'tenant-panel'], [$button->getAttribute('aria-haspopup'), $button->getAttribute('aria-expanded'), $button->getAttribute('aria-controls')]);
        self::assertStringContainsString('Choose a tenant', $button->textContent, 'No tenant open: the switcher stands in for its name.');
        self::assertSame(1, $first->query('/html/body/*[@id="tenant-layer"]/*[@id="tenant-panel"][@hidden]')->length, 'In a layer straight under <body>, hidden until opened.');
        self::assertSame(1, $first->query('//*[@id="tenant-panel"]//form[@data-tenant-search][@action="/tenants"][@method="get"]//input[@name="q"][@type="search"][@data-menu-field]')->length);
        self::assertSame([], $this->texts($first, '//*[@data-tenant-switcher]/a[@data-tenant-link]'), 'Nothing opened yet.');
        self::assertSame(['Tenants you open show up here.'], $this->texts($first, '//*[@id="tenant-panel"]//*[@data-tenant-empty][not(@hidden)]'));
        self::assertSame(['/tenants'], $this->values($first, '//*[@id="tenant-panel"]//a[@data-tenant-all]/@href'), 'All tenants.');

        // The account pages are platform pages for an operator.
        $profile = $this->dom($this->browser($op, 'GET', '/profile'));
        self::assertSame(self::PLATFORM, $this->texts($profile, '//aside//nav[@data-nav-platform]/a'));
        self::assertSame(0, $profile->query('//*[@data-account-platform]')->length);
    }

    public function testAnOperatorInsideATenantHasItsSectionsOnTheLeftAndThePlatformInTheAccountMenu(): void
    {
        $acme = $this->tenant('Acme');
        $globex = $this->tenant('Globex');
        $op = $this->operatorSession();

        $this->browser($op, 'GET', "/tenants/{$acme->publicId}");
        $page = $this->dom($this->browser($op, 'GET', "/tenants/{$globex->publicId}/members"));
        self::assertSame(0, $page->query('//*[@data-nav-platform]')->length, 'One primary menu: the tenant\'s.');
        self::assertSame(['Members'], $this->texts($page, '//aside//*[@data-tenant-tabs]/a[@aria-current="page"]'));
        self::assertSame('Globex', trim((string) $page->query('//aside//*[@data-tenant-heading]')->item(0)?->textContent));
        self::assertSame('/tenants', $page->query('//*[@data-breadcrumb]/a/@href')->item(0)?->nodeValue);

        // The platform menu is a section of the account menu, with its heading, above Your profile.
        self::assertSame(['Platform'], $this->texts($page, '//*[@id="account-menu"]/p[@id="account-platform"]'));
        self::assertSame(self::PLATFORM, $this->texts($page, '//*[@id="account-menu"]//*[@data-account-platform]/a[@role="menuitem"]'));
        self::assertSame(['/dashboard', '/tenants', '/users', '/usage', '/audit', '/raw-events', '/platform/domain-icons', '/platform/ai-assist', '/platform/mail-traces', '/platform/backups', '/platform/forward-domains', '/platform/linked-accounts'], $this->values($page, '//*[@data-account-platform]/a/@href'));
        self::assertSame([...self::PLATFORM, 'Your profile', 'Sessions', 'Light', 'Dark', 'Same as the system', 'Sign out'], $this->texts($page, '//*[@id="account-menu"]//*[@role="menuitem" or @role="menuitemradio"]'));

        // The header names the open tenant on the switcher; its panel lists the recent ones, the open one marked.
        self::assertStringContainsString('Globex', (string) $page->query('//header//button[@data-tenant-button]')->item(0)?->textContent);
        self::assertSame(['Globex', 'Acme'], $this->texts($page, '//*[@data-tenant-switcher]/a[@data-tenant-link]'), 'The newest first.');
        self::assertSame([$globex->publicId], $this->values($page, '//*[@data-tenant-switcher]/a[@aria-current="true"]/@data-tenant-link'));
        self::assertSame([], $this->texts($page, '//*[@id="tenant-panel"]//*[@data-tenant-empty][not(@hidden)]'));

        // A deleted tenant leaves the list when it is opened again.
        $this->services->tenantService()->delete(Actor::system(), $acme->publicId);
        $this->browser($op, 'GET', "/tenants/{$acme->publicId}");
        $again = $this->dom($this->browser($op, 'GET', '/dashboard'));
        self::assertSame(['Globex'], $this->texts($again, '//*[@data-tenant-switcher]/a[@data-tenant-link]'));
    }

    public function testAMemberOfSeveralTenantsSwitchesInTheHeaderAndKeepsTheirLastTenantsSections(): void
    {
        $acme = $this->tenant('Acme');
        $globex = $this->tenant('Globex');
        $user = $this->member($acme, 'member', 'mo.member@example.com');
        $this->services->membershipService()->create($this->operatorActor(), $globex->publicId, ['email' => $user->email, 'role' => 'viewer']);
        $session = $this->signIn($user);

        $page = $this->dom($this->browser($session, 'GET', "/tenants/{$globex->publicId}/api-keys"));
        self::assertSame(0, $page->query('//*[@data-nav-platform] | //*[@data-account-platform]')->length, 'No platform menu anywhere.');
        self::assertSame('Globex', trim((string) $page->query('//aside//*[@data-tenant-heading]')->item(0)?->textContent));
        self::assertStringContainsString('Globex', (string) $page->query('//header//button[@data-tenant-button]')->item(0)?->textContent);
        self::assertSame(['Your tenants'], $this->texts($page, '//*[@id="tenant-panel"]/p[@id="tenant-panel-list"]'));
        self::assertSame(['Acme', 'Globex'], $this->texts($page, '//*[@data-tenant-switcher]/a[@data-tenant-link]'));
        self::assertSame([$globex->publicId], $this->values($page, '//*[@data-tenant-switcher]/a[@aria-current="true"]/@data-tenant-link'));
        self::assertSame(0, $page->query('//*[@id="tenant-panel"]//form | //*[@id="tenant-panel"]//*[@data-tenant-all]')->length, 'No search for a member.');

        // Their profile: the left menu holds the sections of the tenant they last worked in.
        $profile = $this->dom($this->browser($session, 'GET', '/profile'));
        self::assertSame('Globex', trim((string) $profile->query('//aside//*[@data-tenant-heading]')->item(0)?->textContent));
        self::assertSame([], $this->texts($profile, '//aside//*[@data-tenant-tabs]/a[@aria-current]'), 'No section of the tenant is this page.');
        self::assertSame([], $this->values($profile, '//*[@data-tenant-switcher]/a[@aria-current]'), 'No tenant open.');
        self::assertStringContainsString('Choose a tenant', (string) $profile->query('//header//button[@data-tenant-button]')->item(0)?->textContent);

        $this->browser($session, 'GET', "/tenants/{$acme->publicId}");
        $sessions = $this->dom($this->browser($session, 'GET', '/profile/sessions'));
        self::assertSame('Acme', trim((string) $sessions->query('//aside//*[@data-tenant-heading]')->item(0)?->textContent));
    }

    public function testAPersonWithoutATenantHasTheirAccountInTheLeftMenu(): void
    {
        $nobody = $this->signIn($this->plainUser('nobody@example.com'));
        $x = $this->dom($this->browser($nobody, 'GET', '/profile'));
        self::assertSame(['Your profile', 'Sessions'], $this->texts($x, '//aside//nav[@data-nav-account]/a'));
        self::assertSame(['Your profile'], $this->texts($x, '//aside//nav[@data-nav-account]/a[@aria-current="page"]'));
        self::assertSame(0, $x->query('//*[@data-nav-platform] | //*[@data-account-platform] | //*[@data-header-tenant] | //*[@data-tenant-panel]')->length);
    }

    public function testSignedOutThereIsNoMenu(): void
    {
        $page = $this->browser(['token' => '', 'csrf' => ''], 'GET', '/sign-in');
        self::assertSame(200, $page->status, $page->body);
        $x = $this->dom($page);
        self::assertSame(0, $x->query('//aside | //*[@data-header-tenant] | //*[@id="account-menu"] | //*[@id="tenant-panel"]')->length);
    }

    public function testAParentsMemberReachesAChildUnderTheParentAndAChildsOwnMemberSeesOnlyTheChild(): void
    {
        $parent = $this->tenant('Parent Co');
        $owner = $this->member($parent, 'owner', 'owner@parent.example');
        $child = $this->services->tenantService()->createChild($this->operatorActor(), $parent->publicId, ['name' => 'Customer One']);
        $ownerSession = $this->signIn($owner);

        $childPage = $this->dom($this->browser($ownerSession, 'GET', "/tenants/{$child->publicId}"));
        self::assertSame(0, $childPage->query('//*[@data-tenant-panel]')->length, 'One tenant of their own: no switcher panel; the child is reached through its parent.');
        self::assertSame('Customer One', trim((string) $childPage->query('//header//*[@data-header-tenant]')->item(0)?->textContent));
        self::assertSame('Customer One', trim((string) $childPage->query('//*[@data-tenant-heading]')->item(0)?->textContent));
        self::assertSame(0, $childPage->query('//*[@data-nav-platform] | //*[@data-account-platform]')->length);

        // With a second tenant of their own, the switcher marks the parent while they are in its child.
        $other = $this->tenant('Other Co');
        $this->services->membershipService()->create($this->operatorActor(), $other->publicId, ['email' => $owner->email, 'role' => 'member']);
        $ownerSession = $this->signIn($owner);
        $both = $this->dom($this->browser($ownerSession, 'GET', "/tenants/{$child->publicId}"));
        self::assertSame(["/tenants/{$other->publicId}", "/tenants/{$parent->publicId}"], $this->values($both, '//*[@data-tenant-switcher]/a/@href'), 'The child is not listed of its own.');
        self::assertSame([$parent->publicId], $this->values($both, '//*[@data-tenant-switcher]/a[@aria-current="true"]/@data-tenant-link'));
        self::assertSame([], $this->texts($childPage, '//*[@data-tenant-tabs]/a[normalize-space()="Child tenants"]'));
        $parentPage = $this->dom($this->browser($ownerSession, 'GET', "/tenants/{$parent->publicId}"));
        self::assertSame(['Child tenants'], $this->texts($parentPage, '//*[@data-tenant-tabs]/a[normalize-space()="Child tenants"]'));

        $childOwner = $this->signIn($this->member($child, 'owner', 'owner@child.example'));
        self::assertSame("/tenants/{$child->publicId}", $this->browser($childOwner, 'GET', '/')->headers['Location']);
        $own = $this->browser($childOwner, 'GET', "/tenants/{$child->publicId}");
        self::assertSame(200, $own->status, $own->body);
        self::assertStringNotContainsString('Parent Co', $own->body, 'A child\'s own people learn nothing of its parent.');
        self::assertSame("/tenants/{$child->publicId}", $this->dom($own)->query('//header//a[@data-header-tenant]/@href')->item(0)?->nodeValue);
    }

    public function testTheAccountMenuHoldsEverythingAboutThePerson(): void
    {
        $acme = $this->tenant('Acme');
        $user = $this->member($acme, 'member', 'mia.member@example.com');
        $session = $this->signIn($user);
        $x = $this->dom($this->browser($session, 'GET', "/tenants/{$acme->publicId}/api-keys"));

        $button = $x->query('//header//button[@data-account-button]')->item(0);
        self::assertInstanceOf(\DOMElement::class, $button);
        self::assertSame(['menu', 'false', 'account-menu'], [$button->getAttribute('aria-haspopup'), $button->getAttribute('aria-expanded'), $button->getAttribute('aria-controls')]);
        self::assertSame(1, $x->query('//header//*[@data-avatar]')->length, 'The picture next to the name.');
        $menu = $x->query('//*[@id="account-menu"][@role="menu"][@aria-labelledby="account-button"]')->item(0);
        self::assertInstanceOf(\DOMElement::class, $menu);
        self::assertTrue($menu->hasAttribute('hidden'));
        self::assertSame(1, $x->query('/html/body/*[@id="account-layer"]/*[@id="account-menu"]')->length, 'In a layer straight under <body>, where nothing clips it.');
        self::assertSame(['Your profile', 'Sessions', 'Light', 'Dark', 'Same as the system', 'Sign out'], $this->texts($x, '//*[@id="account-menu"]//*[@role="menuitem" or @role="menuitemradio"]'));
        self::assertSame(['true'], $this->values($x, '//*[@id="account-menu"]//*[@role="menuitemradio"][@value="system"]/@aria-checked'), 'The saved theme is checked.');
        self::assertSame(0, $x->query('//aside//a[@href="/profile" or @href="/profile/sessions"]')->length, 'The profile links left the sidebar.');

        // A theme chosen in the menu is saved, and the page comes back.
        $form = $x->query('//*[@id="account-menu"]//form[@action="/profile/theme"]')->item(0);
        self::assertInstanceOf(\DOMElement::class, $form);
        self::assertSame("/tenants/{$acme->publicId}/api-keys", $x->query('.//input[@name="return"]/@value', $form)->item(0)?->nodeValue);
        $saved = $this->browser($session, 'POST', '/profile/theme', ['theme' => 'dark', 'return' => "/tenants/{$acme->publicId}/api-keys"]);
        self::assertSame([303, "/tenants/{$acme->publicId}/api-keys"], [$saved->status, $saved->headers['Location']]);
        self::assertSame('dark', $this->db->value('SELECT theme FROM users WHERE id = ?', [$user->id]));
        $dark = $this->browser($session, 'GET', "/tenants/{$acme->publicId}/api-keys");
        self::assertStringContainsString('<html lang="en" data-theme="dark">', $dark->body);
        self::assertSame(['true'], $this->values($this->dom($dark), '//*[@id="account-menu"]//*[@role="menuitemradio"][@value="dark"]/@aria-checked'));

        // Only a path of this site is followed back; a refused theme says so and changes nothing.
        foreach (['https://elsewhere.example/', '//elsewhere.example/', '/\\elsewhere.example', 'javascript:alert(1)', ''] as $return) {
            self::assertSame('/', $this->browser($session, 'POST', '/profile/theme', ['theme' => 'light', 'return' => $return])->headers['Location'], $return);
        }
        $this->browser($session, 'POST', '/profile/theme', ['theme' => 'neon', 'return' => '/profile']);
        self::assertSame('light', $this->db->value('SELECT theme FROM users WHERE id = ?', [$user->id]));
        self::assertSame(403, $this->browser($session, 'POST', '/profile/theme', ['theme' => 'dark'], csrf: false)->status, 'The form token is required.');
    }

    public function testTheAvatarShowsInitialsOnAToneThatStaysThePersons(): void
    {
        self::assertSame('MM', Pages::avatar('usr_1', 'Mia Member', 'x@example.com')['initials']);
        self::assertSame('MA', Pages::avatar('usr_1', 'Mailkern', 'x@example.com')['initials']);
        self::assertSame('JD', Pages::avatar('usr_1', '', 'jane.doe@example.com')['initials']);
        self::assertSame('ÅS', Pages::avatar('usr_1', 'åse sørensen', 'x@example.com')['initials']);
        self::assertSame(Pages::avatar('usr_2', 'A', 'a@example.com')['tone'], Pages::avatar('usr_2', 'B', 'b@example.com')['tone'], 'The tone follows the person, not the name.');
    }

    public function testViewingAsAUserShowsTheirShellWithTheWayBack(): void
    {
        $acme = $this->tenant('Acme');
        $target = $this->member($acme, 'owner', 'olga.owner@example.com');
        $op = $this->signIn($this->operator('olivia@example.com'));
        $started = $this->httpAs($op, 'POST', "/v1/users/{$target->publicId}/view-as");
        self::assertSame(201, $started->status, $started->body);
        $opened = $this->browser($op, 'GET', (string) $started->data()['start_url']);
        $as = $this->sessionOf($opened);

        self::assertSame("/tenants/{$acme->publicId}", $this->browser($as, 'GET', '/')->headers['Location'], 'The user\'s own landing.');
        $page = $this->browser($as, 'GET', "/tenants/{$acme->publicId}");
        self::assertSame(200, $page->status, $page->body);
        $x = $this->dom($page);
        self::assertSame(1, $x->query('//*[@data-view-as-banner]')->length);
        self::assertSame([], $this->texts($x, '//*[@data-nav-platform]/a'), 'The user\'s sidebar, not the operator\'s.');
        self::assertSame(0, $x->query('//*[@data-account-platform]')->length, 'No platform section: the viewed person is not an operator.');
        self::assertSame('Acme', trim((string) $x->query('//aside//*[@data-tenant-heading]')->item(0)?->textContent));
        self::assertSame("/tenants/{$acme->publicId}", $x->query('//header//a[@data-header-tenant]/@href')->item(0)?->nodeValue);
        self::assertSame(Pages::avatar($target->publicId, $target->name, $target->email)['initials'], trim((string) $x->query('//header//*[@data-avatar]')->item(0)?->textContent), 'The viewed user\'s picture.');
        self::assertSame(['Your profile', 'Sessions', 'Return to my account'], $this->texts($x, '//*[@id="account-menu"]//*[@role="menuitem" or @role="menuitemradio"]'), 'No theme (it is the user\'s to change), and the way back instead of signing out.');
        self::assertSame(1, $x->query('//*[@id="account-menu"]//form[@action="/view-as/return"]')->length);
    }

    /** @return array{token: string, csrf: string} */
    private function sessionOf(Response $opened): array
    {
        foreach ($opened->cookies as $raw) {
            if (str_starts_with($raw, SessionAuth::COOKIE . '=')) {
                $token = explode(';', substr($raw, strlen(SessionAuth::COOKIE) + 1), 2)[0];
                return ['token' => $token, 'csrf' => $this->services->sessionAuth()->csrfToken($token)];
            }
        }
        self::fail('The view-as start set no session cookie.');
    }

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        $out = [];
        foreach ($x->query($query) ?: [] as $node) {
            $out[] = trim((string) preg_replace('/\s+/', ' ', (string) $node->textContent));
        }
        return $out;
    }

    /** @return list<string> */
    private function values(\DOMXPath $x, string $query): array
    {
        $out = [];
        foreach ($x->query($query) ?: [] as $node) {
            $out[] = (string) $node->nodeValue;
        }
        return $out;
    }
}
