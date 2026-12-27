<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Http\Response;
use Mailkern\Kernel\Logger;
use Mailkern\Tests\Fakes\FakeLogoDev;
use Mailkern\Tests\Fakes\FakeOpenRouter;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The AI assist and Domain icons pages, the platform's and a tenant's (#2228): a refused save that carried a key says at
 * the key field that it was not saved, and a setting that is on but serves no one is a warning naming what is missing.
 * The key is in no page, log line or audit event.
 */
final class KeyNotSavedPagesTest extends AppTestCase
{
    private const string MODEL = 'google/gemini-3.8-flash';
    private const string LOST = '//*[@data-field="key"]//*[@data-key-not-saved]';

    private FakeOpenRouter $openRouter;
    private FakeLogoDev $logoDev;
    /** @var resource */
    private $log;
    private string $aiKey;
    private string $iconKey;

    protected function setUp(): void
    {
        parent::setUp();
        $log = fopen('php://memory', 'w+b');
        self::assertIsResource($log);
        $this->log = $log;
        $this->services->useLogger(new Logger('debug', $this->log));
        $this->aiKey = 'sk-or-v1-' . bin2hex(random_bytes(24));
        $this->iconKey = 'sk_' . bin2hex(random_bytes(16));
        $this->openRouter = new FakeOpenRouter();
        $this->openRouter->keys[$this->aiKey] = ['limit' => null, 'limit_remaining' => null, 'limit_reset' => null];
        $this->services->useOpenRouter($this->openRouter);
        $this->logoDev = new FakeLogoDev();
        $this->logoDev->accounts[$this->iconKey] = ['plan' => 'community', 'remaining' => 480, 'allowance' => 500, 'renews_at' => '2027-01-01T00:00:00Z'];
        $this->services->useLogoDevAccount($this->logoDev);
    }

    public function testThePlatformsAiAssist(): void
    {
        $form = ['enabled' => '1', 'model' => self::MODEL, 'monthly_cap_usd' => '50', 'tenant_monthly_cap_usd' => '5', 'zero_retention' => '1', 'region' => 'global'];
        $this->refusals($this->operatorSession(), '/platform/ai-assist', $form, ['monthly_cap_usd' => ''], $this->aiKey, function (bool $down): void {
            $this->openRouter->down = $down;
        }, '//*[@data-ai-state][@data-serves-no-one]', 'it needs the OpenRouter key.');
    }

    public function testThePlatformsDomainIcons(): void
    {
        $session = $this->operatorSession();
        $form = ['enabled' => '1', 'source' => 'api', 'monthly_credit_cap' => '400', 'monthly_request_cap' => '5000'];
        $this->refusals($session, '/platform/domain-icons', $form, ['monthly_credit_cap' => 'lots'], $this->iconKey, function (bool $down): void {
            $this->logoDev->down = $down;
        }, '//*[@data-icons-state][@data-serves-no-one]', 'until you add the logo.dev key');

        $this->refusedLater('platform_domain_icons', $session, '/platform/domain-icons', $form, 'logo.dev refused the key');
    }

    public function testATenantsAiAssist(): void
    {
        $tenant = $this->tenant('Mail Co');
        $session = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/ai-assist";
        self::assertStringContainsString('An OpenRouter key and a model are needed', $this->text($this->browser($session, 'GET', $at), '//*[@data-model-needed]'));
        $form = ['model' => self::MODEL, 'monthly_cap_usd' => '10', 'zero_retention' => '1', 'region' => 'global'];
        $this->refusals($session, $at, $form, ['monthly_cap_usd' => 'lots'], $this->aiKey, function (bool $down): void {
            $this->openRouter->down = $down;
        }, '//*[@data-key-needed]', 'An OpenRouter key is needed');
    }

    public function testATenantsDomainIcons(): void
    {
        $tenant = $this->tenant('Mail Co');
        $session = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/domain-icons";
        $form = ['enabled' => '1', 'source' => 'api', 'monthly_credit_cap' => '200', 'monthly_request_cap' => '5000', 'never_look_up' => '']; // not the default cap: a save of only defaults changes nothing
        $this->refusals($session, $at, $form, ['monthly_credit_cap' => 'lots'], $this->iconKey, function (bool $down): void {
            $this->logoDev->down = $down;
        }, '//*[@data-icons-state][@data-serves-no-one]', 'until you add your logo.dev secret key');

        $this->refusedLater('tenant_domain_icons', $session, $at, $form, 'logo.dev refused your key');
    }

    /** A tenant on the operator's shared account has no key and needs none: no warning. */
    public function testATenantOnTheSharedAccountIsNotWarned(): void
    {
        $tenant = $this->tenant('Mail Co');
        $form = ['enabled' => '1', 'source' => 'api', 'monthly_credit_cap' => '400', 'monthly_request_cap' => '5000', '_version' => '0'];
        self::assertSame(303, $this->browser($this->operatorSession(), 'POST', '/platform/domain-icons', ['key' => $this->iconKey] + $form)->status);
        $session = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$tenant->publicId}/domain-icons";
        self::assertSame(303, $this->browser($session, 'POST', $at, $form)->status);
        $page = $this->browser($session, 'GET', $at);
        self::assertStringContainsString('data-shared-account', $page->body);
        self::assertStringNotContainsString('data-serves-no-one', $page->body);
    }

    /**
     * Refused saves with and without a key, a save without one, and a save with one.
     *
     * @param array<string, mixed> $session
     * @param array<string, string> $form a form the page takes
     * @param array<string, string> $wrong what makes it refused under another field than the key
     * @param callable(bool): void $down whether the service that checks the key is unreachable
     */
    private function refusals(array $session, string $at, array $form, array $wrong, string $key, callable $down, string $warning, string $missing): void
    {
        $pages = [];
        $post = function (array $with) use ($session, $at, $form, &$pages): Response {
            return $pages[] = $this->browser($session, 'POST', $at, $with + $form);
        };
        self::assertSame(0, $this->nodes($this->browser($session, 'GET', $at), self::LOST)->length, 'nothing typed yet');

        $refused = $post($wrong + ['key' => $key, '_version' => '0']);
        self::assertSame(422, $refused->status, $refused->body);
        self::assertSame('The key you typed was not saved. Type it again before you save.', $this->text($refused, self::LOST));
        self::assertSame('', $this->text($refused, '//input[@name="key"]/@value'));
        self::assertStringContainsString('e-key-not-saved', $this->text($refused, '//input[@name="key"]/@aria-describedby'));

        $without = $post($wrong + ['key' => '', '_version' => '0']);
        self::assertSame(422, $without->status);
        self::assertSame(0, $this->nodes($without, self::LOST)->length, 'no key was typed');

        $down(true);
        $unreachable = $post(['key' => $key, '_version' => '0']);
        $down(false);
        self::assertSame(503, $unreachable->status);
        self::assertStringContainsString('was not saved', $this->text($unreachable, self::LOST));

        // saved without the key: the page warns and names it
        self::assertSame(303, $post(['key' => '', '_version' => '0'])->status);
        $on = $pages[] = $this->browser($session, 'GET', $at);
        self::assertStringContainsString($missing, $this->text($on, $warning));
        self::assertStringContainsString('alert-warning', $this->text($on, $warning . '/@class'));

        $stale = $post(['key' => $key, '_version' => '0']);
        self::assertSame(412, $stale->status);
        self::assertStringContainsString('was not saved', $this->text($stale, self::LOST));

        self::assertSame(303, $post(['key' => $key, '_version' => '1'])->status);
        $served = $pages[] = $this->browser($session, 'GET', $at);
        self::assertSame(0, $this->nodes($served, $warning)->length, 'it serves: no warning');
        self::assertSame(0, $this->nodes($served, self::LOST)->length);

        $replacing = $post($wrong + ['key' => $key, '_version' => '2']);
        self::assertStringContainsString('The key set before is still kept.', $this->text($replacing, self::LOST));

        rewind($this->log);
        $kept = stream_get_contents($this->log) . json_encode($this->db->rows('SELECT * FROM audit_events'), JSON_THROW_ON_ERROR);
        foreach ([$kept, ...array_map(static fn (Response $r): string => $r->body, $pages)] as $i => $body) {
            self::assertStringNotContainsString($key, $body, "body $i");
        }
    }

    /**
     * A key logo.dev refused after it was saved serves no one either, and a save says so.
     *
     * @param array<string, mixed> $session
     * @param array<string, string> $form
     */
    private function refusedLater(string $table, array $session, string $at, array $form, string $warning): void
    {
        $this->db->execute("UPDATE $table SET key_refused_at = '2026-12-02 10:00:00'");
        $version = (string) $this->db->value("SELECT version FROM $table");
        $this->browser($session, 'GET', $at); // shows, and so clears, the notices of the saves before
        self::assertSame(303, $this->browser($session, 'POST', $at, ['monthly_credit_cap' => '300', '_version' => $version] + $form)->status);
        $page = $this->browser($session, 'GET', $at);
        self::assertStringContainsString($warning, $this->text($page, '//*[@data-serves-no-one]'));
        self::assertStringContainsString('until you replace the key that logo.dev refused', $this->text($page, '//*[@data-toast]'));
    }

    /** @return \DOMNodeList<\DOMNameSpaceNode|\DOMNode> */
    private function nodes(Response $page, string $query): \DOMNodeList
    {
        $nodes = $this->dom($page)->query($query);
        self::assertInstanceOf(\DOMNodeList::class, $nodes);
        return $nodes;
    }

    private function text(Response $page, string $query): string
    {
        $node = $this->nodes($page, $query)->item(0);
        self::assertNotNull($node, "$query is on the page");
        return trim((string) preg_replace('/\s+/', ' ', (string) $node->textContent));
    }
}
