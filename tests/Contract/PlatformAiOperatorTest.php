<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Ai\AiJmap;
use Mailkern\Kernel\Logger;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeOpenRouter;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Ui\TenantAiPages;

/**
 * The platform's AI assist key on its page and API, and the tenant's page with it (#1884, slice S2 of the plan #1880).
 *
 * - platform_ai.* and /platform/ai-assist are for platform operators only, and the key is in no answer, page, MCP
 *   answer, log line or audit event.
 * - A tenant without a key reads that the platform provides AI assist, and its owners switch it off and on.
 * - The tenant's spend on its own key and on the platform's are shown apart.
 * - A statement accepted under the tenant's own key is shown again once the tenant is on the platform's.
 */
final class PlatformAiOperatorTest extends AppTestCase
{
    private const string PATH = '/v1/platform/ai';
    private const string PAGE = '/platform/ai-assist';
    private const string MODEL = 'mistralai/mistral-small-2603';
    private const string PLATFORM_MODEL = 'google/gemini-3.8-flash';

    private FakeOpenRouter $openRouter;
    /** @var resource */
    private $log;
    private string $platformKey;
    private string $ownKey;
    private Actor $operator;
    private Tenant $tenant;

    protected function setUp(): void
    {
        parent::setUp();
        $log = fopen('php://memory', 'w+b');
        self::assertIsResource($log);
        $this->log = $log;
        $this->services->useLogger(new Logger('debug', $this->log));
        $this->platformKey = 'sk-or-v1-' . bin2hex(random_bytes(24));
        $this->ownKey = 'sk-or-v1-' . bin2hex(random_bytes(24));
        $this->openRouter = new FakeOpenRouter();
        foreach ([$this->platformKey, $this->ownKey] as $key) {
            $this->openRouter->keys[$key] = ['limit' => null, 'limit_remaining' => null, 'limit_reset' => null];
        }
        $this->openRouter->content = 'A summary.';
        $this->services->useOpenRouter($this->openRouter);
        $this->operator = $this->operatorActor();
        $this->tenant = $this->tenant('Mail Co');
    }

    public function testNonOperatorsAreRefusedOnTheApiMcpAndThePage(): void
    {
        $owner = $this->member($this->tenant, 'owner', 'owner@example.com');
        $session = $this->signIn($owner);
        $actors = ['an owner' => $this->actorFor($owner), 'a key with every scope' => $this->key($this->tenant, Scope::ALL, 'All')['actor']];
        foreach ($actors as $who => $actor) {
            foreach ([
                $this->call($actor, 'platform_ai.get'),
                $this->call($actor, 'platform_ai.models'),
                $this->call($actor, 'platform_ai.update', [], [], ['enabled' => true, 'key' => $this->platformKey], ['if-match' => '"v0"']),
                $this->call($actor, 'platform_ai.key_delete'),
            ] as $i => $refused) {
                self::assertSame(403, $refused->status, "$who, call $i");
            }
        }
        self::assertSame(401, $this->http('GET', self::PATH, null)->status);
        foreach ([['GET', self::PAGE, []], ['POST', self::PAGE, ['enabled' => '1', 'key' => $this->platformKey, '_version' => '0']], ['POST', self::PAGE . '/key-remove', []]] as [$method, $path, $form]) {
            $page = $this->browser($session, $method, $path, $form);
            self::assertSame(403, $page->status, "$method $path");
            self::assertStringNotContainsString('name="key"', $page->body);
        }
        self::assertSame([], $this->openRouter->asked, 'no key was even checked');
        self::assertSame(0, (int) $this->db->value('SELECT version FROM platform_ai_settings WHERE id = 1'));
        self::assertStringNotContainsString(self::PAGE, $this->browser($session, 'GET', "/tenants/{$this->tenant->publicId}/ai-assist")->body, 'not in a tenant\'s menu');
    }

    public function testAnOperatorSetsItOnThePageAndTheKeyIsNeverShown(): void
    {
        $session = $this->operatorSession();
        $first = $this->browser($session, 'GET', self::PAGE);
        self::assertSame(200, $first->status, $first->body);
        self::assertStringContainsString('data-active="no"', $first->body);
        $this->assertMatchesResponseSchema('platform_ai.get', 200, $this->call($this->operator, 'platform_ai.get')->body);
        $this->assertMatchesResponseSchema('platform_ai.models', 200, $this->call($this->operator, 'platform_ai.models')->body);
        self::assertSame(428, $this->call($this->operator, 'platform_ai.update', [], [], ['enabled' => true])->status);

        $form = ['enabled' => '1', 'key' => $this->platformKey, 'model' => self::PLATFORM_MODEL, 'monthly_cap_usd' => '', 'tenant_monthly_cap_usd' => '5', 'zero_retention' => '1', 'region' => 'global', '_version' => '0'];
        $refused = $this->browser($session, 'POST', self::PAGE, $form);
        self::assertSame(422, $refused->status, 'the shared cap is required');
        self::assertSame(1, preg_match('~data-error-for="monthly_cap_usd"\s*>[^<]+<~', $refused->body), $refused->body);
        $bodies = [$first->body, $refused->body];
        $saved = $this->browser($session, 'POST', self::PAGE, ['monthly_cap_usd' => '50'] + $form);
        self::assertSame(303, $saved->status, $saved->body);
        $stale = $this->browser($session, 'POST', self::PAGE, ['monthly_cap_usd' => '60', 'key' => ''] + $form);
        self::assertSame(412, $stale->status);
        self::assertStringContainsString(TenantAiPages::STALE, $stale->body);
        // saved again with the key field empty: the key stays
        self::assertSame(303, $this->browser($session, 'POST', self::PAGE, ['monthly_cap_usd' => '60', 'key' => '', '_version' => '1'] + $form)->status);

        $get = $this->call($this->operator, 'platform_ai.get');
        $this->assertMatchesResponseSchema('platform_ai.get', 200, $get->body);
        self::assertSame([true, true, true, self::PLATFORM_MODEL, 60.0, 5.0, 1, 2], [
            $get->body['enabled'], $get->body['active'], $get->body['key']['set'], $get->body['model'], $get->body['monthly_cap_usd'], $get->body['tenant_monthly_cap_usd'], $get->body['tenants_on_key'], $get->body['version'],
        ]);
        $page = $this->browser($session, 'GET', self::PAGE);
        self::assertStringContainsString('data-active="yes"', $page->body);
        self::assertStringContainsString('A key is set', $page->body);
        $tool = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'platform_ai_get', 'arguments' => []]], $this->operator);
        self::assertStringContainsString('platform_ai', (string) json_encode($tool));
        $bodies = [...$bodies, $stale->body, $page->body, (string) json_encode($get->body), (string) json_encode($tool), $this->browser($this->signIn($this->member($this->tenant, 'owner', 'owner@example.com')), 'GET', "/tenants/{$this->tenant->publicId}/ai-assist")->body];
        $sealed = (string) $this->db->value('SELECT key_sealed FROM platform_ai_settings WHERE id = 1');
        self::assertNotSame('', $sealed);

        self::assertSame(303, $this->browser($session, 'POST', self::PAGE . '/key-remove')->status);
        self::assertNull($this->db->value('SELECT key_sealed FROM platform_ai_settings WHERE id = 1'));
        $removed = $this->call($this->operator, 'platform_ai.key_delete');
        $this->assertMatchesResponseSchema('platform_ai.key_delete', 200, $removed->body);
        self::assertSame([false, false], [$removed->body['key']['set'], $removed->body['active']]);

        rewind($this->log);
        $bodies[] = (string) stream_get_contents($this->log);
        $bodies[] = (string) json_encode($this->db->rows('SELECT * FROM audit_events'));
        self::assertGreaterThan(0, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'platform_ai.key_set'"));
        foreach ($bodies as $i => $body) {
            self::assertStringNotContainsString($this->platformKey, $body, "body $i");
            self::assertStringNotContainsString(substr($this->platformKey, 9, 16), $body, "a part of the key in body $i");
            self::assertStringNotContainsString($sealed, $body, "the sealed key in body $i");
        }
    }

    public function testATenantReadsThatThePlatformProvidesItAndSwitchesItOffAndOn(): void
    {
        $this->platform();
        $session = $this->signIn($this->member($this->tenant, 'owner', 'owner@example.com'));
        $at = "/tenants/{$this->tenant->publicId}/ai-assist";
        $mailbox = $this->mailbox();

        $page = $this->browser($session, 'GET', $at);
        self::assertSame(200, $page->status, $page->body);
        self::assertStringContainsString('data-provided-by="platform"', $page->body);
        self::assertStringContainsString('AI assist is provided by the platform', $page->body);
        self::assertStringContainsString('The operator of this mail service chose the model and pays for each use', $page->body);
        self::assertStringNotContainsString('data-model-needed', $page->body);
        self::assertNotNull($this->aiJmap()->capability($mailbox));

        self::assertSame(303, $this->browser($session, 'POST', "$at/switch", ['enabled' => '0', '_version' => '0'])->status);
        self::assertNull($this->aiJmap()->capability($mailbox), 'no AI on the platform\'s key');
        $off = $this->get();
        $this->assertMatchesResponseSchema('tenant_ai.get', 200, $off);
        self::assertSame([false, false, null, true], [$off['enabled'], $off['on'], $off['provided_by'], $off['platform']['available']]);
        $page = $this->browser($session, 'GET', $at);
        self::assertStringContainsString('data-ai-switch="on"', $page->body);
        self::assertStringNotContainsString('data-platform-notice', $page->body);
        self::assertSame(0, $this->call($this->operator, 'platform_ai.get')->body['tenants_on_key']);

        self::assertSame(412, $this->browser($session, 'POST', "$at/switch", ['enabled' => '1', '_version' => '0'])->status, 'a stale page');
        self::assertSame(303, $this->browser($session, 'POST', "$at/switch", ['enabled' => '1', '_version' => '1'])->status);
        self::assertSame([true, true, 'platform'], [$this->get()['enabled'], $this->get()['on'], $this->get()['provided_by']]);
        self::assertSame(['tenant_ai.disabled', 'tenant_ai.enabled'], $this->db->column("SELECT action FROM audit_events WHERE action LIKE 'tenant\\_ai.%' ORDER BY id"));

        // its own key wins on the page too; the switch turns that off as well
        $this->own();
        self::assertSame(['tenant', self::MODEL], [$this->get()['provided_by'], $this->get()['model']]);
        self::assertStringNotContainsString('data-platform-notice', $this->browser($session, 'GET', $at)->body);
        self::assertSame(303, $this->browser($session, 'POST', "$at/switch", ['enabled' => '0', '_version' => (string) $this->get()['version']])->status);
        self::assertNull($this->aiJmap()->capability($mailbox));
        self::assertTrue($this->get()['key']['set'], 'the key stays');

        $member = $this->signIn($this->member($this->tenant, 'member', 'member@example.com'));
        self::assertSame(403, $this->browser($member, 'POST', "$at/switch", ['enabled' => '1', '_version' => '4'])->status);
        self::assertFalse($this->get()['enabled']);
    }

    public function testTheSpendOnEachKeyIsShownApartAndTheOperatorSeesTheSplit(): void
    {
        $this->platform();
        $this->own();
        $other = $this->tenant('Other Co');
        foreach ([[$this->tenant->id, 5_000_000, 9, 3_000_000, 4], [$other->id, 7_000_000, 2, 7_000_000, 2]] as [$id, $spent, $actions, $platformSpent, $platformActions]) {
            $this->db->insert('tenant_ai_usage', ['tenant_id' => $id, 'month' => '2026-12', 'spent_micro_usd' => $spent, 'actions' => $actions, 'platform_spent_micro_usd' => $platformSpent, 'platform_actions' => $platformActions]);
        }
        $this->db->execute("UPDATE platform_ai_settings SET spent_micro_usd = 11000000, spent_month = '2026-12' WHERE id = 1");

        $s = $this->get();
        self::assertSame([2.0, 5, 3.0, 4], [$s['usage']['spent_usd'], $s['usage']['actions'], $s['platform']['spent_usd'], $s['platform']['actions']]);
        $session = $this->signIn($this->member($this->tenant, 'owner', 'owner@example.com'));
        $page = $this->dom($this->browser($session, 'GET', "/tenants/{$this->tenant->publicId}/ai-assist"));
        self::assertStringStartsWith('$2.00 of $10.00, 5 actions.', trim((string) $page->query('//*[@data-spent]')->item(0)?->textContent));
        self::assertStringStartsWith('$3.00, 4 actions.', trim((string) $page->query('//*[@data-platform-spent]')->item(0)?->textContent));

        $usage = $this->call($this->operator, 'platform_ai.get')->body['usage'];
        self::assertSame(11.0, $usage['spent_usd'], 'an erased tenant\'s spend is in the total');
        self::assertSame([
            ['tenant_id' => $other->publicId, 'name' => 'Other Co', 'spent_usd' => 7.0, 'actions' => 2],
            ['tenant_id' => $this->tenant->publicId, 'name' => 'Mail Co', 'spent_usd' => 3.0, 'actions' => 4],
        ], $usage['tenants']);
        self::assertStringContainsString('data-split-tenant="' . $other->publicId . '"', $this->browser($this->operatorSession(), 'GET', self::PAGE)->body);
    }

    public function testAStatementAcceptedUnderTheTenantsKeyIsShownAgainOnThePlatforms(): void
    {
        $mailbox = $this->mailbox();
        $this->own();
        $this->aiJmap()->call($mailbox, 'AiSettings/set', ['noticeSeen' => true, 'language' => 'da']);
        self::assertNull($this->summarize($mailbox));
        $this->platform();
        self::assertNull($this->summarize($mailbox), 'the operator\'s setting changes nothing for a tenant on its own key');

        $removed = $this->call($this->operator, 'tenant_ai.key_delete', ['tenant' => $this->tenant->publicId]);
        self::assertSame([200, 'platform'], [$removed->status, $removed->body['provided_by']]);
        self::assertSame('noticeRequired', $this->summarize($mailbox));
        $cap = $this->aiJmap()->capability($mailbox);
        self::assertNotNull($cap);
        self::assertSame(['enabled' => true, 'noticeSeenAt' => null, 'language' => 'da'], $cap['settings'], 'the rest of the user\'s setting stays');
        self::assertCount(2, $this->openRouter->chats, 'nothing went to the platform\'s key');
        $this->aiJmap()->call($mailbox, 'AiSettings/set', ['noticeSeen' => true]);
        self::assertNull($this->summarize($mailbox));

        // accepted on the platform's key: a pause of it or a change of the cap asks nobody again
        foreach ([['enabled' => false], ['enabled' => true], ['monthly_cap_usd' => 70]] as $change) {
            $this->update($change);
        }
        self::assertNull($this->summarize($mailbox));
    }

    /** A tenant that had a key before the platform's key existed: its users' acceptance was of that key. */
    public function testAStatementOfAKeyRemovedEarlierIsShownAgainWhenThePlatformStarts(): void
    {
        $mailbox = $this->mailbox();
        $this->aiJmap()->call($mailbox, 'AiSettings/set', ['noticeSeen' => true]);
        $this->platform();
        self::assertSame('noticeRequired', $this->summarize($mailbox));
        self::assertSame([], $this->openRouter->chats);
    }

    private function platform(): void
    {
        $this->update(['enabled' => true, 'key' => $this->platformKey, 'model' => self::PLATFORM_MODEL, 'monthly_cap_usd' => 50]);
    }

    /** @param array<string, mixed> $input */
    private function update(array $input): void
    {
        $version = $this->call($this->operator, 'platform_ai.get')->body['version'];
        $result = $this->call($this->operator, 'platform_ai.update', [], [], $input, ['if-match' => "\"v$version\""]);
        self::assertSame(200, $result->status, (string) json_encode($result->body));
        $this->assertMatchesResponseSchema('platform_ai.update', 200, $result->body);
    }

    /** The tenant sets a key of its own. */
    private function own(): void
    {
        $result = $this->call($this->operator, 'tenant_ai.update', ['tenant' => $this->tenant->publicId], [], ['key' => $this->ownKey, 'model' => self::MODEL], ['if-match' => "\"v{$this->get()['version']}\""]);
        self::assertSame(200, $result->status, (string) json_encode($result->body));
    }

    /** @return array<string, mixed> */
    private function get(): array
    {
        return $this->call($this->operator, 'tenant_ai.get', ['tenant' => $this->tenant->publicId])->body;
    }

    /** The type of the error, or null when the call ran. */
    private function summarize(Actor $mailbox): ?string
    {
        return $this->aiJmap()->call($mailbox, 'Ai/summarize', ['text' => 'Does Thursday work?'])['error']['type'] ?? null;
    }

    private function aiJmap(): AiJmap
    {
        return new AiJmap($this->db, $this->services->assistService(), $this->services->mailboxAiService());
    }

    private function mailbox(): Actor
    {
        $directory = $this->services->mailDirectory();
        $directory->addDomain($this->tenant, 'mail.example.com', Actor::system());
        $m = $directory->addMailbox($this->tenant, 'one@mail.example.com', 'mailbox-password-0123456789', Actor::system(), 5_000_000, null, ['imap', 'smtp', 'jmap']);
        return Actor::mailbox($m->id, $m->publicId, $m->address, $this->tenant->id, $this->tenant->publicId);
    }
}
