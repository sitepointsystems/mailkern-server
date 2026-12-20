<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Http\Response;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The resource pages through the real kernel with a signed-in operator: the list with its tabs and
 * kebab menus, the create and edit forms with the API's errors, and the delete, restore and permanent
 * delete modals and actions.
 */
final class ResourcePagesTest extends AppTestCase
{
    /** @var array{token: string, csrf: string, session_id: int} */
    private array $op;

    protected function setUp(): void
    {
        parent::setUp();
        $this->op = $this->signIn($this->operator());
    }

    public function testTheListHasTabsACreateButtonAndAKebabPerRow(): void
    {
        $tenant = $this->tenant('Acme');
        $page = $this->browser($this->op, 'GET', '/tenants');
        self::assertSame(200, $page->status);
        $x = $this->dom($page);
        self::assertSame('Tenants', trim((string) $x->query('//h1')->item(0)?->textContent));
        self::assertSame(['Active', 'Deleted', 'All'], $this->texts($x, '//*[@data-tab]'));
        self::assertSame('page', $x->query('//*[@data-tab="active"]/@aria-current')->item(0)?->nodeValue);
        self::assertSame('/tenants/new', $x->query('//a[@data-create]/@href')->item(0)?->nodeValue);
        self::assertSame('Create tenant', trim((string) $x->query('//a[@data-create]')->item(0)?->textContent));

        $row = "//tr[@data-row='{$tenant->publicId}']";
        self::assertSame(['Edit', 'Dashboard', 'API keys', 'Members', 'SES connections', 'Domains', 'Mail domains', 'Mailboxes', 'Shared mailboxes', 'Import sources', 'Domain icons', 'AI assist', 'Mail traces', 'Spam', 'Quarantine', 'eDiscovery', 'Messages', 'SMTP', 'Suppressions', 'Webhooks', 'Usage', 'Child tenants', 'Audit log', 'Delete'], $this->texts($x, "//*[@data-kebab-for='{$tenant->publicId}']//*[@role='menuitem']"));
        self::assertSame("/tenants/{$tenant->publicId}/delete", $x->query("//*[@data-kebab-for='{$tenant->publicId}']//*[@data-action='delete']/@data-modal-url")->item(0)?->nodeValue);
        self::assertStringContainsString('kebab-item-danger', (string) $x->query("//*[@data-kebab-for='{$tenant->publicId}']//*[@data-action='delete']/@class")->item(0)?->nodeValue);
        $this->assertNoDestructiveControlOutsideAKebab($page);
    }

    public function testTheDeletedTabOffersRestoreAndPermanentDeleteOnly(): void
    {
        $tenant = $this->tenant('Gone');
        $this->services->tenantService()->delete(Actor::system(), $tenant->publicId);
        self::assertSame(1, $this->dom($this->browser($this->op, 'GET', '/tenants'))->query('//*[@data-empty]')->length);

        $page = $this->browser($this->op, 'GET', '/tenants', query: ['state' => 'deleted']);
        $x = $this->dom($page);
        self::assertSame('page', $x->query('//*[@data-tab="deleted"]/@aria-current')->item(0)?->nodeValue);
        self::assertSame(0, $x->query('//a[@data-create]')->length, 'No create button on the Deleted tab.');
        self::assertSame(['Restore', 'Delete permanently'], $this->texts($x, "//*[@data-kebab-for='{$tenant->publicId}']//*[@role='menuitem']"));
        self::assertStringContainsString('by system', $page->body);
        $this->assertNoDestructiveControlOutsideAKebab($page);
    }

    public function testSearchFiltersTheList(): void
    {
        $this->tenant('Alpha');
        $this->tenant('Bravo');
        $x = $this->dom($this->browser($this->op, 'GET', '/tenants', query: ['q' => 'brav']));
        self::assertSame(1, $x->query('//tr[@data-row]')->length);
        self::assertSame('brav', $x->query('//input[@name="q"]/@value')->item(0)?->nodeValue);
        self::assertStringContainsString('No tenants match', $this->browser($this->op, 'GET', '/tenants', query: ['q' => 'zulu'])->body);
    }

    public function testCreateShowsTheApiErrorsUnderEachFieldAndThenSaves(): void
    {
        $form = $this->dom($this->browser($this->op, 'GET', '/tenants/new'));
        self::assertSame('Create tenant', trim((string) $form->query('//h1')->item(0)?->textContent));
        self::assertSame(1, $form->query('//form[@data-validate]//input[@name="_csrf"]')->length);

        $invalid = $this->browser($this->op, 'POST', '/tenants', ['name' => '', 'status' => 'active']);
        self::assertSame(422, $invalid->status);
        $x = $this->dom($invalid);
        self::assertSame('Name is required.', trim((string) $x->query('//*[@data-error-for="name"]')->item(0)?->textContent));
        self::assertSame('true', $x->query('//input[@name="name"]/@aria-invalid')->item(0)?->nodeValue);

        $saved = $this->browser($this->op, 'POST', '/tenants', ['name' => 'Fresh', 'status' => 'suspended']);
        self::assertSame([303, '/tenants'], [$saved->status, $saved->headers['Location']]);
        self::assertSame('suspended', $this->db->value("SELECT status FROM tenants WHERE name = 'Fresh'"));
        $after = $this->dom($this->browser($this->op, 'GET', '/tenants'));
        self::assertSame(['Tenant created.'], $this->texts($after, '//*[@data-toast="ok"]/span'));
        self::assertSame([], $this->texts($this->dom($this->browser($this->op, 'GET', '/tenants')), '//*[@data-toast]/span'), 'A toast shows once.');
    }

    public function testEditKeepsTheVersionAndExplainsAConcurrentChange(): void
    {
        $tenant = $this->tenant('Before');
        $form = $this->dom($this->browser($this->op, 'GET', "/tenants/{$tenant->publicId}/edit"));
        self::assertSame('1', $form->query('//input[@name="_version"]/@value')->item(0)?->nodeValue);
        self::assertSame('Before', $form->query('//input[@name="name"]/@value')->item(0)?->nodeValue);

        $this->services->tenantService()->update(Actor::system(), $tenant->publicId, 1, ['name' => 'Changed elsewhere']);
        $stale = $this->browser($this->op, 'POST', "/tenants/{$tenant->publicId}", ['_version' => '1', 'name' => 'Mine', 'status' => 'active']);
        self::assertSame(412, $stale->status);
        $x = $this->dom($stale);
        self::assertStringContainsString('Someone changed this tenant after you opened it', (string) $x->query('//*[@data-form-error]')->item(0)?->textContent);
        self::assertSame('2', $x->query('//input[@name="_version"]/@value')->item(0)?->nodeValue, 'Saving again uses the current version.');

        $saved = $this->browser($this->op, 'POST', "/tenants/{$tenant->publicId}", ['_version' => '2', 'name' => 'Mine', 'status' => 'active']);
        self::assertSame(303, $saved->status);
        self::assertSame('Mine', $this->db->value('SELECT name FROM tenants WHERE id = ?', [$tenant->id]));
    }

    public function testTheDeleteModalNamesTheRecordAndWhatHappens(): void
    {
        $tenant = $this->tenant('Acme');
        $modal = $this->browser($this->op, 'GET', "/tenants/{$tenant->publicId}/delete");
        $x = $this->dom($modal);
        self::assertSame('Delete tenant "Acme"?', trim((string) $x->query('//h2')->item(0)?->textContent));
        self::assertStringContainsString('Its API keys stop working and its members lose access at once', $modal->body);
        self::assertSame("/tenants/{$tenant->publicId}/delete", $x->query('//form/@action')->item(0)?->nodeValue);
        self::assertSame(1, $x->query('//*[@data-modal-close]')->length);
        self::assertStringNotContainsString('<html', $modal->body, 'A modal is a fragment loaded into the page.');

        $done = $this->browser($this->op, 'POST', "/tenants/{$tenant->publicId}/delete");
        self::assertSame([303, '/tenants'], [$done->status, $done->headers['Location']]);
        self::assertNotNull($this->db->value('SELECT deleted_at FROM tenants WHERE id = ?', [$tenant->id]));

        $restoreModal = $this->dom($this->browser($this->op, 'GET', "/tenants/{$tenant->publicId}/restore"));
        self::assertSame('Restore tenant "Acme"?', trim((string) $restoreModal->query('//h2')->item(0)?->textContent));
        $restored = $this->browser($this->op, 'POST', "/tenants/{$tenant->publicId}/restore");
        self::assertSame('/tenants?state=deleted', $restored->headers['Location']);
        self::assertNull($this->db->value('SELECT deleted_at FROM tenants WHERE id = ?', [$tenant->id]));
    }

    public function testThePermanentDeleteModalShowsThePreviewAndNeedsTheNameTyped(): void
    {
        $tenant = $this->tenant('Acme');
        $this->key($tenant);
        $this->services->tenantService()->delete(Actor::system(), $tenant->publicId);

        $modal = $this->browser($this->op, 'GET', "/tenants/{$tenant->publicId}/delete-permanently");
        $x = $this->dom($modal);
        self::assertSame('Delete tenant "Acme" permanently?', trim((string) $x->query('//h2')->item(0)?->textContent));
        self::assertStringContainsString('API keys of this tenant', (string) $x->query('//*[@data-will-delete]')->item(0)?->textContent);
        self::assertSame('Acme', $x->query('//*[@data-confirm-match]/@data-confirm-match')->item(0)?->nodeValue);
        self::assertSame('disabled', $x->query('//*[@data-confirm-submit]/@disabled')->item(0)?->nodeValue);
        $token = (string) $x->query('//input[@name="confirm_token"]/@value')->item(0)?->nodeValue;

        $mistyped = $this->browser($this->op, 'POST', "/tenants/{$tenant->publicId}/delete-permanently", ['confirm_token' => $token, 'confirm_name' => 'acme']);
        self::assertSame('/tenants?state=deleted', $mistyped->headers['Location']);
        self::assertNotNull($this->db->value('SELECT id FROM tenants WHERE id = ?', [$tenant->id]));
        self::assertSame(['The name you typed did not match, so nothing was deleted.'], $this->texts($this->dom($this->browser($this->op, 'GET', '/tenants')), '//*[@data-toast="error"]/span'));

        $this->browser($this->op, 'POST', "/tenants/{$tenant->publicId}/delete-permanently", ['confirm_token' => $token, 'confirm_name' => 'Acme']);
        self::assertNull($this->db->value('SELECT id FROM tenants WHERE id = ?', [$tenant->id]));
    }

    public function testABlockedPermanentDeleteHasNoButton(): void
    {
        $tenant = $this->tenant('Busy');
        $this->services->tenantService()->delete(Actor::system(), $tenant->publicId);
        $this->tenantJob($tenant, 'running');
        $x = $this->dom($this->browser($this->op, 'GET', "/tenants/{$tenant->publicId}/delete-permanently"));
        self::assertStringContainsString('running now', (string) $x->query('//*[@data-blocked]')->item(0)?->textContent);
        self::assertSame(0, $x->query('//form')->length);
    }

    public function testThePermanentDeleteModalOfAnActiveRecordSaysWhy(): void
    {
        $tenant = $this->tenant('Live');
        $x = $this->dom($this->browser($this->op, 'GET', "/tenants/{$tenant->publicId}/delete-permanently"));
        self::assertSame(1, $x->query('//*[@data-preview-error]')->length);
        self::assertSame(0, $x->query('//form')->length);
    }

    public function testAFormWithoutItsCsrfTokenChangesNothing(): void
    {
        $tenant = $this->tenant('Safe');
        $refused = $this->browser($this->op, 'POST', "/tenants/{$tenant->publicId}/delete", csrf: false);
        self::assertSame(403, $refused->status);
        self::assertStringContainsString('Form expired', $refused->body);
        self::assertNull($this->db->value('SELECT deleted_at FROM tenants WHERE id = ?', [$tenant->id]));
    }

    public function testANewApiKeyShowsItsSecretOnceInAModal(): void
    {
        $tenant = $this->tenant('Acme');
        $base = "/tenants/{$tenant->publicId}/api-keys";
        $form = $this->dom($this->browser($this->op, 'GET', "$base/new"));
        self::assertSame(Scope::DEFAULT, $this->values($form, '//input[@name="scopes[]"][@checked]/@value'), 'The default scopes are ticked, delete scopes are not.');

        $created = $this->browser($this->op, 'POST', $base, ['name' => 'Server', 'scopes' => [Scope::API_KEYS_READ], 'expires_at' => '']);
        self::assertSame(200, $created->status, $created->body);
        $x = $this->dom($created);
        $secret = trim((string) $x->query('//*[@data-secret-modal]//pre')->item(0)?->textContent);
        self::assertMatchesRegularExpression('/^mk_[0-9a-f]{48}$/', $secret);
        self::assertSame(1, $x->query('//*[@data-secret-modal]//*[@data-copy]')->length);
        self::assertStringStartsWith('Server (', $this->services->apiKeyAuthenticator()->authenticate($secret, null)->label);

        $again = $this->browser($this->op, 'GET', $base);
        self::assertStringNotContainsString($secret, $again->body, 'The secret is never shown again.');
        self::assertStringContainsString(substr($secret, 0, 11), $again->body, 'The prefix identifies it.');
        self::assertStringContainsString('Tenants / Acme', preg_replace('/\s+/', ' ', (string) $this->dom($again)->query('//main/p[1]')->item(0)?->textContent));
    }

    public function testAnApiKeyEditFormShowsTheErrorsOfTheApi(): void
    {
        $tenant = $this->tenant('Acme');
        $key = $this->key($tenant);
        $invalid = $this->browser($this->op, 'POST', "/tenants/{$tenant->publicId}/api-keys/{$key['id']}", ['_version' => '1', 'name' => 'Ok', 'scopes' => [Scope::AUDIT_READ], 'expires_at' => '2001-01-01T00:00']);
        self::assertSame(422, $invalid->status);
        self::assertSame('Expiry must be in the future.', trim((string) $this->dom($invalid)->query('//*[@data-error-for="expires_at"]')->item(0)?->textContent));
    }

    public function testUsersPagesCreateAndEditPeople(): void
    {
        $badEmail = $this->dom($this->browser($this->op, 'POST', '/users', ['email' => 'bad', 'name' => 'X', 'password' => 'a long enough secret']));
        self::assertSame('E-mail must be a valid e-mail address.', trim((string) $badEmail->query('//*[@data-error-for="email"]')->item(0)?->textContent));
        self::assertSame('bad', $badEmail->query('//input[@name="email"]/@value')->item(0)?->nodeValue);
        self::assertSame(0, $badEmail->query('//input[@name="password"]')->length, 'No password to type in: Mailkern makes one (work item #334).');

        // The new user's initial password is shown once, with the e-mail address and a ready invitation.
        $created = $this->browser($this->op, 'POST', '/users', ['email' => 'new@example.com', 'name' => 'New', 'password' => 'a long enough secret', 'is_operator' => '1']);
        self::assertSame(200, $created->status, $created->body);
        $shown = $this->dom($created);
        self::assertSame('User created: give them this', trim((string) $shown->query('//*[@id="initial-title"]')->item(0)?->textContent));
        self::assertMatchesRegularExpression(\Mailkern\Auth\InitialPassword::PATTERN, trim((string) $shown->query('//*[@data-initial-value]')->item(0)?->textContent));
        self::assertSame(0, $shown->query('//form[@data-check-sign-in]')->length, 'nobody views as an operator');
        $user = $this->services->userRepository()->liveByEmail('new@example.com');
        self::assertNotNull($user);
        self::assertSame([true, true], [$user->operator, $user->mustChangePassword]);
        self::assertFalse(password_verify('a long enough secret', $user->passwordHash), 'a password field the form does not have is ignored');

        $edit = $this->dom($this->browser($this->op, 'GET', "/users/{$user->publicId}/edit"));
        self::assertSame('checked', $edit->query('//input[@name="is_operator"]/@checked')->item(0)?->nodeValue);
        self::assertSame(303, $this->browser($this->op, 'POST', "/users/{$user->publicId}", ['_version' => '1', 'email' => 'new@example.com', 'name' => 'Renamed', 'password' => ''])->status);
        $after = $this->services->userRepository()->byId($user->id);
        self::assertSame(['Renamed', false, $user->passwordHash], [$after?->name, $after?->operator, $after?->passwordHash], 'An empty password keeps the current one; an unticked box clears the flag.');

        $list = $this->dom($this->browser($this->op, 'GET', '/users'));
        self::assertSame(['Edit', 'Sessions', 'New initial password', 'View as', 'Delete'], $this->texts($list, "//*[@data-kebab-for='{$user->publicId}']//*[@role='menuitem']"));
    }

    public function testRefusalsFromTheApiBecomeMessages(): void
    {
        $self = $this->services->userRepository()->liveByEmail('operator@example.com');
        self::assertNotNull($self);
        $this->browser($this->op, 'POST', "/users/{$self->publicId}/delete");
        self::assertStringContainsString('last active operator', implode(' ', $this->texts($this->dom($this->browser($this->op, 'GET', '/users')), '//*[@data-toast="error"]/span')));
        self::assertSame(404, $this->browser($this->op, 'GET', '/tenants/tnt_00000000000000000000000000/edit')->status);
    }

    private function assertNoDestructiveControlOutsideAKebab(Response $page): void
    {
        $x = $this->dom($page);
        $outside = $x->query('//*[@data-modal-url][not(ancestor::*[@data-kebab-menu])] | //form[@method="post"][contains(@action, "delete") or contains(@action, "restore") or contains(@action, "revoke")][not(ancestor::*[@data-kebab-menu])]');
        self::assertSame(0, $outside->length, 'Destructive actions live only in kebab menus.');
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
