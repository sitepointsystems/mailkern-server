<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Support\AppTestCase;

/**
 * The members pages and what a member sees: an owner manages the tenant's members through the list,
 * the forms and the kebab modals; members land in their tenant, find it in the navigation and on their
 * profile, and see only the controls their role allows. The API stays the judge of every action.
 */
final class MemberPagesTest extends AppTestCase
{
    public function testAnOwnerAddsChangesRemovesRestoresAndErasesAMember(): void
    {
        $tenant = $this->tenant('Acme');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $this->plainUser('pat@example.com');
        $base = "/tenants/{$tenant->publicId}/members";

        $list = $this->dom($this->browser($owner, 'GET', $base));
        self::assertSame('Members', trim((string) $list->query('//h1')->item(0)?->textContent));
        self::assertSame("$base/new", $list->query('//a[@data-create]/@href')->item(0)?->nodeValue);
        self::assertSame(['Dashboard', 'API keys', 'Members', 'SES connections', 'Domains', 'Mail domains', 'Mailboxes', 'Shared mailboxes', 'Import sources', 'Domain icons', 'AI assist', 'Mail traces', 'Spam', 'Quarantine', 'eDiscovery', 'Messages', 'SMTP', 'Suppressions', 'Webhooks', 'Usage', 'Child tenants', 'Audit log'], $this->texts($list, '//*[@data-tenant-tabs]/a'));
        self::assertSame('page', $list->query('//*[@data-tenant-tabs]/a[3]/@aria-current')->item(0)?->nodeValue);
        self::assertSame('Owner', trim((string) $list->query('//*[@data-role]')->item(0)?->textContent));

        $form = $this->dom($this->browser($owner, 'GET', "$base/new"));
        self::assertSame('member', $form->query('//select[@name="role"]/option[@selected]/@value')->item(0)?->nodeValue, 'New members default to the member role.');
        $unknown = $this->browser($owner, 'POST', $base, ['email' => 'nobody@example.com', 'role' => 'viewer', 'name' => '']);
        self::assertSame(422, $unknown->status, 'An unknown address needs a name, for the account that is created.');
        self::assertStringContainsString('Enter the person\'s name', (string) $this->dom($unknown)->query('//*[@data-error-for="name"]')->item(0)?->textContent);
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM users WHERE email = 'nobody@example.com'"));

        self::assertSame(303, $this->browser($owner, 'POST', $base, ['email' => 'pat@example.com', 'role' => 'viewer'])->status);
        $id = (string) $this->db->value("SELECT m.public_id FROM memberships m JOIN users u ON u.id = m.user_id WHERE u.email = 'pat@example.com'");
        $x = $this->dom($this->browser($owner, 'GET', $base));
        $row = "//tr[@data-row='$id']";
        self::assertSame(['Edit', 'Delete'], $this->texts($x, "//*[@data-kebab-for='$id']//*[@role='menuitem']"));
        self::assertStringContainsString('Viewer', (string) $x->query($row)->item(0)?->textContent);

        $edit = $this->dom($this->browser($owner, 'GET', "$base/$id/edit"));
        self::assertSame(0, $edit->query('//input[@name="email"]')->length, 'The person of a membership cannot be changed, only the role.');
        self::assertSame(303, $this->browser($owner, 'POST', "$base/$id", ['_version' => '1', 'role' => 'member'])->status);
        self::assertSame('member', $this->db->value('SELECT role FROM memberships WHERE public_id = ?', [$id]));

        $modal = $this->browser($owner, 'GET', "$base/$id/delete");
        self::assertStringContainsString('lose access to this tenant', $modal->body);
        $this->browser($owner, 'POST', "$base/$id/delete");
        $deleted = $this->dom($this->browser($owner, 'GET', $base, query: ['state' => 'deleted']));
        self::assertSame(['Restore', 'Delete permanently'], $this->texts($deleted, "//*[@data-kebab-for='$id']//*[@role='menuitem']"));
        $this->browser($owner, 'POST', "$base/$id/restore");
        self::assertNull($this->db->value('SELECT deleted_at FROM memberships WHERE public_id = ?', [$id]));

        $this->browser($owner, 'POST', "$base/$id/delete");
        $confirm = $this->dom($this->browser($owner, 'GET', "$base/$id/delete-permanently"));
        self::assertSame('pat@example.com', $confirm->query('//*[@data-confirm-match]/@data-confirm-match')->item(0)?->nodeValue);
        $token = (string) $confirm->query('//input[@name="confirm_token"]/@value')->item(0)?->nodeValue;
        $this->browser($owner, 'POST', "$base/$id/delete-permanently", ['confirm_token' => $token, 'confirm_name' => 'pat@example.com']);
        self::assertNull($this->db->value('SELECT id FROM memberships WHERE public_id = ?', [$id]));
    }

    public function testRefusalsOfTheMemberRulesBecomeMessages(): void
    {
        $tenant = $this->tenant('Acme');
        $ownerUser = $this->member($tenant, 'owner', 'owner@example.com');
        $owner = $this->signIn($ownerUser);
        $base = "/tenants/{$tenant->publicId}/members";
        $own = (string) $this->db->value('SELECT public_id FROM memberships WHERE user_id = ?', [$ownerUser->id]);

        $this->browser($owner, 'POST', "$base/$own/delete");
        self::assertStringContainsString('last owner', implode(' ', $this->texts($this->dom($this->browser($owner, 'GET', $base)), '//*[@data-toast="error"]/span')));
        $demote = $this->browser($owner, 'POST', "$base/$own", ['_version' => '1', 'role' => 'viewer']);
        self::assertSame(409, $demote->status);
        self::assertStringContainsString('last owner', (string) $this->dom($demote)->query('//*[@data-form-error]')->item(0)?->textContent);
        self::assertNull($this->db->value('SELECT deleted_at FROM memberships WHERE public_id = ?', [$own]));
    }

    public function testAViewerSeesTheTenantButNoControlsTheirRoleDoesNotAllow(): void
    {
        $tenant = $this->tenant('Acme');
        $this->member($tenant, 'owner', 'owner@example.com');
        $this->key($tenant, name: 'Server');
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));

        $home = $this->browser($viewer, 'GET', '/');
        self::assertSame("/tenants/{$tenant->publicId}", $home->headers['Location'], 'A member lands on the dashboard of their tenant (work item #719).');

        $keys = $this->browser($viewer, 'GET', "/tenants/{$tenant->publicId}/api-keys");
        self::assertSame(200, $keys->status, $keys->body);
        $x = $this->dom($keys);
        self::assertSame(['API keys'], $this->texts($x, '//aside//*[@data-tenant-tabs]/a[@aria-current="page"]'), 'The left menu is the tenant\'s sections (work item #742).');
        self::assertSame(0, $x->query('//aside//a[@href="/profile" or @href="/profile/sessions"]')->length, 'The profile links are in the account menu.');
        self::assertSame(0, $x->query('//*[@data-nav-platform] | //*[@data-account-platform] | //a[@href="/tenants"]')->length, 'Members do not see the operator pages.');
        self::assertSame(0, $x->query('//a[@data-create]')->length);
        self::assertSame(0, $x->query('//*[@data-kebab]')->length, 'A viewer can neither edit nor delete, so the rows have no menu.');
        self::assertSame(['Acme Viewer'], [preg_replace('/\s+/', ' ', trim((string) $x->query('//*[@data-breadcrumb]')->item(0)?->textContent))], 'No link to the Tenants page.');

        $members = $this->dom($this->browser($viewer, 'GET', "/tenants/{$tenant->publicId}/members"));
        $emails = $this->texts($members, '//tr[@data-row]/td[1]');
        sort($emails);
        self::assertSame(['owner@example.com', 'viewer@example.com'], $emails);
        self::assertSame(0, $members->query('//a[@data-create]')->length);

        $audit = $this->browser($viewer, 'GET', "/tenants/{$tenant->publicId}/audit");
        self::assertSame(200, $audit->status, $audit->body);
        self::assertStringContainsString('api_key.created', $audit->body);

        self::assertSame(403, $this->browser($viewer, 'POST', "/tenants/{$tenant->publicId}/members", ['email' => 'owner@example.com', 'role' => 'viewer'])->status, 'The API refuses what the page does not offer.');
        self::assertSame(403, $this->browser($viewer, 'GET', '/tenants')->status);
    }

    public function testAMemberRoleMayCreateKeysButNotDeleteThem(): void
    {
        $tenant = $this->tenant('Acme');
        $this->member($tenant, 'owner');
        $key = $this->key($tenant, name: 'Server');
        $member = $this->signIn($this->member($tenant, 'member'));
        $x = $this->dom($this->browser($member, 'GET', "/tenants/{$tenant->publicId}/api-keys"));
        self::assertSame(1, $x->query('//a[@data-create]')->length);
        self::assertSame(['Edit'], $this->texts($x, "//*[@data-kebab-for='{$key['id']}']//*[@role='menuitem']"));
        self::assertSame(0, $this->dom($this->browser($member, 'GET', "/tenants/{$tenant->publicId}/members"))->query('//a[@data-create]')->length);
    }

    public function testAnotherTenantsPagesDoNotExistForAMember(): void
    {
        $mine = $this->tenant('Mine');
        $theirs = $this->tenant('Theirs');
        $owner = $this->signIn($this->member($mine, 'owner'));
        foreach (['api-keys', 'members', 'audit', 'members/new'] as $page) {
            $response = $this->browser($owner, 'GET', "/tenants/{$theirs->publicId}/$page");
            self::assertSame(404, $response->status, $page);
            self::assertStringNotContainsString('Theirs', $response->body, $page);
        }
    }

    public function testTheProfileListsThePersonsTenantsAndAPersonWithoutOneLandsThere(): void
    {
        $a = $this->tenant('Alpha');
        $person = $this->member($a, 'viewer');
        $x = $this->dom($this->browser($this->signIn($person), 'GET', '/profile'));
        self::assertSame(['Alpha'], $this->texts($x, '//*[@data-my-tenants]//tr[@data-row]/td[1]'));

        $loner = $this->signIn($this->plainUser('loner@example.com'));
        self::assertSame('/profile', $this->browser($loner, 'GET', '/')->headers['Location']);
        self::assertStringContainsString('not a member of any tenant', $this->browser($loner, 'GET', '/profile')->body);

        $op = $this->operatorSession();
        self::assertSame(0, $this->dom($this->browser($op, 'GET', '/profile'))->query('//*[@data-my-tenants]')->length, 'Operators reach every tenant from the Tenants page.');
    }

    public function testOperatorsReachTheTenantsMembersAndAuditFromItsKebab(): void
    {
        $tenant = $this->tenant('Acme');
        $this->member($tenant, 'owner', 'owner@example.com');
        $op = $this->operatorSession();
        $members = $this->dom($this->browser($op, 'GET', "/tenants/{$tenant->publicId}/members"));
        self::assertSame(['owner@example.com'], array_map('trim', $this->texts($members, '//tr[@data-row]/td[1]')));
        self::assertSame(['/tenants'], $this->texts($members,'//*[@id="account-menu"]//*[@data-account-platform]/a[normalize-space()="Tenants"]/@href'), 'Inside a tenant the platform menu is in the account menu (work item #742).');
        self::assertSame('/tenants', $members->query('//*[@data-breadcrumb]/a/@href')->item(0)?->nodeValue);

        $audit = $this->dom($this->browser($op, 'GET', "/tenants/{$tenant->publicId}/audit"));
        self::assertSame("/tenants/{$tenant->publicId}/audit", $audit->query('//main//form[@role="search"]/@action')->item(0)?->nodeValue);
        self::assertStringContainsString('membership.created', (string) $audit->query('//table')->item(0)?->textContent);
        self::assertStringNotContainsString('user.created', (string) $audit->query('//table')->item(0)?->textContent, 'Only this tenant\'s events.');
    }

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        $out = [];
        foreach ($x->query($query) ?: [] as $node) {
            $out[] = trim((string) $node->textContent);
        }
        return $out;
    }
}
