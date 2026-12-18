<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Every form acts once (work item #707, QA report 1): each POST form carries a one-time token (`_once`), and a
 * second POST with the same token does nothing again. It is led to the first one's result, or told calmly that it
 * was sent already; a first POST that did nothing (a form with errors) leaves the token usable.
 */
final class DoubleSubmitTest extends AppTestCase
{
    /** @var array{token: string, csrf: string, session_id: int} */
    private array $op;

    protected function setUp(): void
    {
        parent::setUp();
        $this->op = $this->signIn($this->operator());
    }

    public function testEveryPostFormOfAPageCarriesItsOwnOneTimeToken(): void
    {
        $tenant = $this->tenant('Acme');
        foreach (['/tenants/new', '/profile', "/tenants/{$tenant->publicId}/members/new", "/tenants/{$tenant->publicId}/delete", "/tenants/{$tenant->publicId}/api-keys/new"] as $path) {
            $x = $this->dom($this->browser($this->op, 'GET', $path));
            $forms = $x->query('//form[@method="post"]');
            self::assertGreaterThan(0, $forms->length, $path);
            $tokens = [];
            foreach ($forms as $form) {
                $token = (string) $x->query('.//input[@name="_once"]/@value', $form)->item(0)?->nodeValue;
                self::assertMatchesRegularExpression('/^[0-9a-f]{32}$/', $token, "$path: a POST form without its one-time token.");
                $tokens[] = $token;
            }
            self::assertSame($tokens, array_values(array_unique($tokens)), "$path: two forms share a token.");
        }
        self::assertNotSame($this->token('/tenants/new'), $this->token('/tenants/new'), 'Each drawing of a form has a fresh token.');
    }

    public function testEveryPostFormInTheTemplatesCarriesTheToken(): void
    {
        $root = dirname(__DIR__, 2) . '/templates';
        $files = new \RecursiveIteratorIterator(new \RecursiveDirectoryIterator($root, \FilesystemIterator::SKIP_DOTS));
        foreach ($files as $file) {
            $twig = (string) file_get_contents((string) $file);
            self::assertSame(substr_count($twig, 'method="post"'), substr_count($twig, 'name="_once"'), "$file: every POST form needs <input type=\"hidden\" name=\"_once\" value=\"{{ form_once() }}\">.");
        }
    }

    public function testADoubleSubmitOfCreateTenantMakesOneTenant(): void
    {
        $once = $this->token('/tenants/new');
        $first = $this->browser($this->op, 'POST', '/tenants', ['name' => 'Twice', 'status' => 'active', '_once' => $once]);
        $second = $this->browser($this->op, 'POST', '/tenants', ['name' => 'Twice', 'status' => 'active', '_once' => $once]);

        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM tenants WHERE name = 'Twice'"));
        self::assertSame([303, '/tenants'], [$first->status, $first->headers['Location']]);
        self::assertSame([303, '/tenants'], [$second->status, $second->headers['Location']], 'The repeat goes where the first went.');
        $toasts = $this->texts($this->dom($this->browser($this->op, 'GET', '/tenants')), '//*[@data-toast]/span');
        self::assertSame(['Tenant created.', 'This form was sent already, so it was not sent again.'], $toasts);

        // A new drawing of the form, with its new token, creates again: that is a new tenant, not a repeat.
        $this->browser($this->op, 'POST', '/tenants', ['name' => 'Twice', 'status' => 'active', '_once' => $this->token('/tenants/new')]);
        self::assertSame(2, (int) $this->db->value("SELECT COUNT(*) FROM tenants WHERE name = 'Twice'"));
    }

    public function testAFormWithErrorsLeavesTheTokenUsable(): void
    {
        $once = $this->token('/tenants/new');
        self::assertSame(422, $this->browser($this->op, 'POST', '/tenants', ['name' => '', 'status' => 'active', '_once' => $once])->status);
        $saved = $this->browser($this->op, 'POST', '/tenants', ['name' => 'Fixed', 'status' => 'active', '_once' => $once]);
        self::assertSame(303, $saved->status);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM tenants WHERE name = 'Fixed'"));
    }

    public function testARepeatedApiKeyCreateShowsNoSecondKeyAndNoSecondSecret(): void
    {
        $tenant = $this->tenant('Acme');
        $once = $this->token("/tenants/{$tenant->publicId}/api-keys/new");
        $form = ['name' => 'Once', 'scopes' => [Scope::API_KEYS_READ], '_once' => $once];
        $first = $this->browser($this->op, 'POST', "/tenants/{$tenant->publicId}/api-keys", $form);
        self::assertSame(200, $first->status);
        $second = $this->browser($this->op, 'POST', "/tenants/{$tenant->publicId}/api-keys", $form);

        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM api_keys WHERE name = 'Once'"));
        self::assertSame(200, $second->status);
        self::assertSame('This form was sent already, so it was not sent again.', trim((string) $this->dom($second)->query('//*[@data-error-message]')->item(0)?->textContent));
    }

    public function testARepeatedConfirmFromAModalAnswersInTheModal(): void
    {
        $tenant = $this->tenant('Acme');
        $key = $this->key($tenant, [Scope::API_KEYS_READ], 'Doomed');
        $path = "/tenants/{$tenant->publicId}/api-keys/{$key['id']}/delete";
        $once = (string) $this->dom($this->browser($this->op, 'GET', $path))->query('//form//input[@name="_once"]/@value')->item(0)?->nodeValue;

        $first = $this->browser($this->op, 'POST', $path, ['_once' => $once]);
        self::assertSame(303, $first->status);
        $audit = (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'api_key.deleted'");
        $second = $this->browser($this->op, 'POST', $path, ['_once' => $once]);
        self::assertSame([303, $first->headers['Location']], [$second->status, $second->headers['Location']]);
        self::assertSame($audit, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'api_key.deleted'"), 'Nothing was done the second time.');

        // A modal form answered in place the first time (Add member): the repeat answers in place too.
        $add = "/tenants/{$tenant->publicId}/members";
        $once = $this->token("$add/new");
        $member = ['email' => 'once@example.com', 'name' => 'Once Person', 'role' => 'viewer', '_once' => $once];
        self::assertSame(200, $this->browser($this->op, 'POST', $add, $member, headers: ['X-Mailkern-Modal' => '1'])->status);
        $repeat = $this->browser($this->op, 'POST', $add, $member, headers: ['X-Mailkern-Modal' => '1']);
        self::assertSame(1, $this->dom($repeat)->query('//*[@data-already-done]')->length);
        self::assertStringNotContainsString('<html', $repeat->body);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM users WHERE email = 'once@example.com'"));
    }

    public function testATokenIsTheSessionsOwn(): void
    {
        $once = $this->token('/tenants/new');
        $this->browser($this->op, 'POST', '/tenants', ['name' => 'Mine', 'status' => 'active', '_once' => $once]);
        $other = $this->operatorSession();
        $this->browser($other, 'POST', '/tenants', ['name' => 'Theirs', 'status' => 'active', '_once' => $once]);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM tenants WHERE name = 'Theirs'"), 'Another session is not stopped by this one\'s token.');
    }

    public function testTheScriptDisablesTheButtonsOnTheFirstSubmitAndDialogsFitTheWindow(): void
    {
        $root = dirname(__DIR__, 2) . '/resources';
        $js = (string) file_get_contents("$root/js/app.js");
        self::assertStringContainsString("form.hasAttribute('data-busy')", $js, 'A second submit of a busy form is dropped.');
        self::assertStringContainsString('b.disabled = true', $js);
        $css = (string) file_get_contents("$root/css/app.css");
        self::assertMatchesRegularExpression('/\.modal-panel \{[^}]*max-height: calc\(100dvh - 2rem\);[^}]*overflow-y: auto;/', $css, 'A dialog taller than the window scrolls inside itself (QA report 2).');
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

    private function token(string $path): string
    {
        // The page's own form, not the header's "Sign out".
        $token = (string) $this->dom($this->browser($this->op, 'GET', $path))->query('//form[@method="post"][@action!="/sign-out"]//input[@name="_once"]/@value')->item(0)?->nodeValue;
        self::assertNotSame('', $token, "$path has no one-time token.");
        return $token;
    }
}
