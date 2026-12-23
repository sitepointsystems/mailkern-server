<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Ai\TenantAiService;
use Mailkern\Http\Response;
use Mailkern\Kernel\Logger;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Tenancy\Role;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeOpenRouter;
use Mailkern\Tests\Support\AppTestCase;

/**
 * AI assist, slice S1 (#1465, plan #1433 and its S1 addendum): a tenant's own OpenRouter key, the model, the monthly
 * cap, zero retention and the region, over HTTP, MCP (tenant_ai.get only) and the page.
 *
 * - Owners only (tenant_ai:read and :write, held by no member or viewer, given to a key only by name); another tenant 404.
 * - A key is checked with OpenRouter's GET /key (a fake: no real call in any test); a 401 is refused and nothing is kept.
 * - The key is sealed for the tenant, and never in an answer, the page, the MCP tool, the audit or a log line: a random
 *   canary key is searched for in each.
 * - The model must be a text model of OpenRouter's (faked) list, and a cap is required.
 * - Removing the key deletes the sealed value.
 */
final class TenantAiApiTest extends AppTestCase
{
    private FakeOpenRouter $openRouter;
    /** @var resource */
    private $log;
    private string $canary;

    protected function setUp(): void
    {
        parent::setUp();
        $log = fopen('php://memory', 'w+b');
        self::assertIsResource($log);
        $this->log = $log;
        $this->services->useLogger(new Logger('debug', $this->log));
        $this->canary = 'sk-or-v1-' . bin2hex(random_bytes(24));
        $this->openRouter = new FakeOpenRouter();
        $this->openRouter->keys[$this->canary] = ['limit' => 5, 'limit_remaining' => 4.75, 'limit_reset' => 'monthly'];
        $this->services->useOpenRouter($this->openRouter);
    }

    public function testOwnersOnlyAndAnotherTenantGets404(): void
    {
        foreach ([Scope::TENANT_AI_READ, Scope::TENANT_AI_WRITE] as $scope) {
            self::assertContains($scope, Scope::ALL);
            self::assertContains($scope, Role::scopes(Role::OWNER));
            self::assertNotContains($scope, Role::scopes(Role::MEMBER));
            self::assertNotContains($scope, Role::scopes(Role::VIEWER));
            self::assertNotContains($scope, Scope::DEFAULT);
        }
        $tenant = $this->tenant('Mail Co');
        $path = "/v1/tenants/{$tenant->publicId}/ai";
        $none = $this->http('GET', $path, $this->aiKey($tenant));
        self::assertSame(200, $none->status, $none->body);
        $this->assertMatchesResponseSchema('tenant_ai.get', 200, $none->data());
        // no default model (#1679)
        self::assertSame([false, false, null, null, 10.0, true, 'global', 0, '"v0"'], [
            $none->data()['key']['set'], $none->data()['on'], $none->data()['model'], $none->data()['provider'], $none->data()['monthly_cap_usd'], $none->data()['zero_retention'],
            $none->data()['region'], $none->data()['version'], $none->headers['ETag'] ?? null,
        ]);

        foreach (['member', 'viewer'] as $role) {
            $session = $this->signIn($this->member($tenant, $role, "$role@example.com"));
            self::assertSame([403, 'missing_scope'], $this->answer($this->httpAs($session, 'GET', $path)), $role);
            self::assertSame([403, 'missing_scope'], $this->answer($this->httpAs($session, 'PATCH', $path, ['key' => $this->canary], ['If-Match' => '"v0"'])), $role);
            self::assertSame([403, 'missing_scope'], $this->answer($this->httpAs($session, 'DELETE', "$path/key")), $role);
            self::assertSame([403, 'missing_scope'], $this->answer($this->httpAs($session, 'GET', "$path/models")), $role);
            self::assertSame(403, $this->browser($session, 'GET', "/tenants/{$tenant->publicId}/ai-assist")->status, $role);
        }
        // a key without the scopes asked for by name is refused too, and a reading key cannot change it
        $plain = $this->key($tenant, Scope::DEFAULT, 'Plain')['secret'];
        self::assertSame([403, 'missing_scope'], $this->answer($this->http('GET', $path, $plain)));
        $readOnly = $this->key($tenant, [Scope::TENANT_AI_READ], 'Reader')['secret'];
        self::assertSame(200, $this->http('GET', $path, $readOnly)->status);
        self::assertSame([403, 'missing_scope'], $this->answer($this->http('PATCH', $path, $readOnly, ['key' => $this->canary], ['If-Match' => '"v0"'])));
        self::assertSame([403, 'missing_scope'], $this->answer($this->http('DELETE', "$path/key", $readOnly)));

        // another tenant's owner and its keys: as if the tenant did not exist
        $other = $this->tenant('Other');
        $theirs = $this->key($other)['secret'];
        self::assertSame(404, $this->http('GET', $path, $theirs)->status);
        self::assertSame(404, $this->http('PATCH', $path, $theirs, ['key' => $this->canary], ['If-Match' => '"v0"'])->status);
        self::assertSame(404, $this->http('DELETE', "$path/key", $theirs)->status);
        self::assertSame(404, $this->http('GET', "$path/models", $theirs)->status);
        $stranger = $this->signIn($this->member($other, 'owner', 'stranger@example.com'));
        self::assertSame(404, $this->browser($stranger, 'GET', "/tenants/{$tenant->publicId}/ai-assist")->status);

        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenant_ai_settings'));
        self::assertSame([], $this->openRouter->asked, 'nothing refused reaches OpenRouter');
    }

    public function testTheKeyIsCheckedSealedAndNeverShown(): void
    {
        $tenant = $this->tenant('Mail Co');
        $owner = $this->key($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/ai";
        $bodies = [];

        $set = $this->http('PATCH', $path, $owner['secret'], ['key' => " {$this->canary} ", 'monthly_cap_usd' => 12.5], ['If-Match' => '"v0"']);
        self::assertSame(200, $set->status, $set->body);
        $this->assertMatchesResponseSchema('tenant_ai.update', 200, $set->data());
        $bodies[] = $set->body;
        self::assertSame([$this->canary], $this->openRouter->asked, 'OpenRouter, and only OpenRouter, saw the key, trimmed');
        $data = $set->data();
        self::assertSame([true, 12.5, 1, '"v1"'], [$data['key']['set'], $data['monthly_cap_usd'], $data['version'], $set->headers['ETag'] ?? null]);
        self::assertSame(['limit_usd' => 5.0, 'limit_remaining_usd' => 4.75, 'limit_reset' => 'monthly'], $data['key_check']);
        self::assertSame('2026-12-03T12:00:00.000Z', $data['key']['set_at']);

        $bodies[] = $this->http('GET', $path, $owner['secret'])->body;
        $bodies[] = $this->call($owner['actor'], 'tenant_ai.get', ['tenant' => $tenant->publicId])->toResponse()->body;
        $tool = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'tenant_ai_get', 'arguments' => ['tenant' => $tenant->publicId]]], $owner['actor']);
        self::assertTrue($tool['result']['structuredContent']['key']['set']);
        $bodies[] = json_encode($tool, JSON_THROW_ON_ERROR);
        $list = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 2, 'method' => 'tools/list', 'params' => []], $owner['actor']);
        $names = array_column($list['result']['tools'], 'name');
        self::assertContains('tenant_ai_get', $names);
        self::assertSame([], array_values(array_filter($names, static fn (string $n): bool => str_starts_with($n, 'tenant_ai_') && $n !== 'tenant_ai_get')), 'MCP reads the setting only');
        // a refusal of the next key does not quote it either
        $wrong = 'sk-or-v1-' . bin2hex(random_bytes(20));
        $refused = $this->http('PATCH', $path, $owner['secret'], ['key' => $wrong], ['If-Match' => '"v1"']);
        self::assertSame([422, ['/key'], 'key_refused'], [$refused->status, array_column($refused->data()['errors'] ?? [], 'pointer'), $refused->data()['errors'][0]['code'] ?? null]);
        $bodies[] = $refused->body;
        $session = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $page = $this->browser($session, 'GET', "/tenants/{$tenant->publicId}/ai-assist");
        self::assertSame(200, $page->status, $page->body);
        self::assertStringContainsString('A key is set', $page->body);
        $bodies[] = $page->body;
        $bodies[] = $this->browser($session, 'POST', "/tenants/{$tenant->publicId}/ai-assist", ['model' => 'mistralai/mistral-small-2603', 'monthly_cap_usd' => 'lots', 'key' => $this->canary, 'region' => 'global', '_version' => '1'])->body;
        $bodies[] = $this->http('GET', '/v1/audit-events', $owner['secret'], query: ['limit' => 100])->body;

        $stored = (string) $this->db->value('SELECT key_sealed FROM tenant_ai_settings WHERE tenant_id = ?', [$tenant->id]);
        self::assertStringStartsWith('v1.', $stored);
        self::assertSame($this->canary, $this->services->tenantSecret()->open(TenantAiService::AREA, $tenant->publicId, TenantAiService::PURPOSE, $stored));
        // a copy on another tenant's row does not open there
        $other = $this->tenant('Other');
        try {
            $this->services->tenantSecret()->open(TenantAiService::AREA, $other->publicId, TenantAiService::PURPOSE, $stored);
            self::fail('another tenant opened the key');
        } catch (CryptoException) {
        }
        $actions = array_column($this->db->rows("SELECT action FROM audit_events WHERE action LIKE 'tenant_ai.%' ORDER BY id"), 'action');
        self::assertSame(['tenant_ai.cap_changed', 'tenant_ai.key_set'], $actions);
        $audit = implode("\n", array_map(static fn (array $r): string => json_encode($r, JSON_THROW_ON_ERROR), $this->db->rows('SELECT * FROM audit_events')));
        rewind($this->log);
        $logged = (string) stream_get_contents($this->log);
        foreach ([$this->canary, $wrong] as $secret) {
            foreach ($bodies as $i => $body) {
                self::assertStringNotContainsString($secret, $body, "answer $i");
            }
            self::assertStringNotContainsString($secret, $audit);
            self::assertStringNotContainsString($secret, $logged);
            self::assertStringNotContainsString($secret, $stored);
        }
    }

    public function testAWrongKeyAndAnUnreachableOpenRouterAreRefusedAndNothingIsKept(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->aiKey($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/ai";
        $patch = fn (array $body): Response => $this->http('PATCH', $path, $secret, $body, ['If-Match' => '"v0"']);

        foreach (['', '   ', 'not a key', 'sk-or-v1', 'sk-or-v1-' . str_repeat('a', TenantAiService::MAX_KEY_LENGTH), "sk-or-v1-abc\nsk-or-v1-abc"] as $nonsense) {
            $r = $patch(['key' => $nonsense]);
            self::assertSame([422, ['/key']], [$r->status, array_column($r->data()['errors'] ?? [], 'pointer')], json_encode($nonsense));
        }
        self::assertSame(422, $patch(['key' => $this->canary, 'secret' => 'x'])->status, 'no other field is taken');
        self::assertSame([], $this->openRouter->asked, 'what is not a key is never sent to OpenRouter');

        $refused = $patch(['key' => 'sk-or-v1-' . bin2hex(random_bytes(20))]);
        self::assertSame([422, 'key_refused'], [$refused->status, $refused->data()['errors'][0]['code'] ?? null], $refused->body);
        $this->assertMatchesResponseSchema('tenant_ai.update', 422, $refused->data());
        $this->openRouter->down = true;
        self::assertSame([503, 'openrouter_unavailable'], $this->answer($patch(['key' => $this->canary])));
        $this->openRouter->down = false;
        foreach ([500, 429] as $status) {
            $this->openRouter->status = $status;
            self::assertSame([503, 'openrouter_unavailable'], $this->answer($patch(['key' => $this->canary])), "OpenRouter answered $status");
        }
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenant_ai_settings'), 'nothing is kept');
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action LIKE 'tenant_ai.%'"));
    }

    public function testTheModelMustBeATextModelOfOpenRoutersListAndACapIsRequired(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->aiKey($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/ai";
        $patch = fn (array $body, int $v = 0): Response => $this->http('PATCH', $path, $secret, $body, ['If-Match' => "\"v$v\""]);

        $models = $this->http('GET', "$path/models", $secret);
        self::assertSame(200, $models->status, $models->body);
        $this->assertMatchesResponseSchema('tenant_ai.models', 200, $models->data());
        self::assertSame(['google/gemini-3.8-flash', 'mistralai/mistral-small-2603'], array_column($models->data()['data'], 'id'), 'text out only, and a usable price');

        foreach (['example/image-maker' => 'model_unknown', 'openrouter/auto' => 'model_unknown', 'nobody/no-such-model' => 'model_unknown', 'not a model' => 'format', '' => 'required'] as $model => $code) {
            $r = $patch(['model' => $model]);
            self::assertSame([422, ['/model'], $code], [$r->status, array_column($r->data()['errors'] ?? [], 'pointer'), $r->data()['errors'][0]['code'] ?? null], $model);
        }
        foreach ([[null, 'type'], [0, 'range'], [0.001, 'range'], [100001, 'range'], ['ten', 'type']] as [$value, $code]) {
            $r = $patch(['monthly_cap_usd' => $value]);
            self::assertSame([422, ['/monthly_cap_usd'], $code], [$r->status, array_column($r->data()['errors'] ?? [], 'pointer'), $r->data()['errors'][0]['code'] ?? null], json_encode($value));
        }
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM tenant_ai_settings'));

        $ok = $patch(['model' => 'google/gemini-3.8-flash', 'monthly_cap_usd' => 3.25, 'zero_retention' => false, 'region' => 'eu']);
        self::assertSame(200, $ok->status, $ok->body);
        self::assertSame(['google/gemini-3.8-flash', 'google', 3.25, false, 'eu', false, 1], [
            $ok->data()['model'], $ok->data()['provider'], $ok->data()['monthly_cap_usd'], $ok->data()['zero_retention'], $ok->data()['region'], $ok->data()['key']['set'], $ok->data()['version'],
        ]);
        self::assertSame([], $this->openRouter->asked, 'no key given, none checked');
        self::assertSame([412, 428], [$patch(['monthly_cap_usd' => 4])->status, $this->http('PATCH', $path, $secret, ['monthly_cap_usd' => 4])->status], 'a stale version and none at all');
        $same = $patch(['model' => 'google/gemini-3.8-flash', 'monthly_cap_usd' => 3.25], 1);
        self::assertSame([200, 1], [$same->status, $same->data()['version']], 'the same values change nothing');
    }

    public function testThePageOffersEveryProvidersModelsInASelect(): void
    {
        // #1661: a datalist prefilled with the default model only offered the Mistral entries; a select offers all
        $tenant = $this->tenant('Mail Co');
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $page = $this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/ai-assist");
        self::assertSame(200, $page->status);
        self::assertStringNotContainsString('<datalist', $page->body);
        self::assertSame(1, preg_match('~<select id="f-model" name="model"[^>]*>(.*?)</select>~s', $page->body, $select), 'the model is a select');
        preg_match_all('~<optgroup label="([^"]+)">~', $select[1], $groups);
        self::assertGreaterThan(1, count($groups[1]), 'more than one provider: ' . implode(', ', $groups[1]));
        preg_match_all('~<option value="([^"]+)"( selected)?>~', $select[1], $options);
        self::assertSame(['google/gemini-3.8-flash', 'mistralai/mistral-small-2603'], $options[1]);
        // #1679: no default model, so none of them is chosen until the tenant picks one
        self::assertSame(['', ''], $options[2], 'no model is chosen for the tenant');
        self::assertStringContainsString('<option value="" selected data-model-none>Pick a model</option>', $select[1]);
        self::assertStringNotContainsString('data-model-gone', $select[1]);
    }

    public function testRemovingTheKeyDeletesTheSealedValue(): void
    {
        $tenant = $this->tenant('Mail Co');
        $secret = $this->aiKey($tenant);
        $path = "/v1/tenants/{$tenant->publicId}/ai";
        self::assertSame(200, $this->http('PATCH', $path, $secret, ['key' => $this->canary, 'model' => 'google/gemini-3.8-flash'], ['If-Match' => '"v0"'])->status);
        self::assertNotNull($this->db->value('SELECT key_sealed FROM tenant_ai_settings WHERE tenant_id = ?', [$tenant->id]));

        $removed = $this->http('DELETE', "$path/key", $secret);
        self::assertSame(200, $removed->status, $removed->body);
        $this->assertMatchesResponseSchema('tenant_ai.key_delete', 200, $removed->data());
        self::assertSame([false, null, 'google/gemini-3.8-flash', 2], [$removed->data()['key']['set'], $removed->data()['key']['set_at'], $removed->data()['model'], $removed->data()['version']]);
        $row = $this->db->row('SELECT key_sealed, key_set_at, key_set_by_label FROM tenant_ai_settings WHERE tenant_id = ?', [$tenant->id]);
        self::assertSame(['key_sealed' => null, 'key_set_at' => null, 'key_set_by_label' => null], $row);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'tenant_ai.key_removed'"));

        // none kept: nothing to do, nothing audited
        self::assertSame(200, $this->http('DELETE', "$path/key", $secret)->status);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'tenant_ai.key_removed'"));
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        self::assertStringContainsString('No key is set', $this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/ai-assist")->body);
    }

    public function testADeletedTenantCannotChangeItButCanRemoveItsKey(): void
    {
        $tenant = $this->tenant('Mail Co');
        $session = $this->operatorSession();
        $path = "/v1/tenants/{$tenant->publicId}/ai";
        self::assertSame(200, $this->httpAs($session, 'PATCH', $path, ['key' => $this->canary], ['If-Match' => '"v0"'])->status);
        $this->services->tenantService()->delete($this->operatorActor(), $tenant->publicId);
        self::assertSame([409, 'parent_deleted'], $this->answer($this->httpAs($session, 'PATCH', $path, ['monthly_cap_usd' => 5], ['If-Match' => '"v1"'])));
        self::assertSame(200, $this->httpAs($session, 'DELETE', "$path/key")->status);
        self::assertNull($this->db->value('SELECT key_sealed FROM tenant_ai_settings WHERE tenant_id = ?', [$tenant->id]));
    }

    /** This month's spend is in the answer; the prune keeps this month and the twelve before it. */
    public function testTheMonthsUseIsShownAndOldMonthsArePruned(): void
    {
        $tenant = $this->tenant('Mail Co');
        $other = $this->tenant('Other');
        foreach ([[$tenant->id, '2025-11', 9_000_000, 9], [$tenant->id, '2025-12', 1_000_000, 1], [$tenant->id, '2026-12', 2_345_000, 7], [$other->id, '2024-01', 5, 1]] as [$id, $month, $spent, $actions]) {
            $this->db->insert('tenant_ai_usage', ['tenant_id' => $id, 'month' => $month, 'spent_micro_usd' => $spent, 'actions' => $actions]);
        }
        $got = $this->http('GET', "/v1/tenants/{$tenant->publicId}/ai", $this->aiKey($tenant));
        self::assertSame(['month' => '2026-12', 'spent_usd' => 2.345, 'actions' => 7, 'renews_on' => '2027-01-01'], $got->data()['usage'], $got->body);

        self::assertSame('2025-12', \Mailkern\Ai\TenantAiUsagePruneTask::firstKeptMonth($this->clock->now()));
        self::assertSame('removed 2', (new \Mailkern\Ai\TenantAiUsagePruneTask($this->db))->run($this->clock->now()));
        self::assertSame(['2025-12', '2026-12'], array_column($this->db->rows('SELECT month FROM tenant_ai_usage ORDER BY month'), 'month'));
    }

    private function aiKey(Tenant $tenant): string
    {
        return $this->key($tenant, [Scope::TENANT_AI_READ, Scope::TENANT_AI_WRITE], 'AI key')['secret'];
    }

    /** @return array{0: int, 1: ?string} */
    private function answer(Response $response): array
    {
        return [$response->status, $response->data()['code'] ?? null];
    }
}
