<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Ai\AiJmap;
use Mailkern\Ai\PlatformAiSettings;
use Mailkern\Ai\TenantAiService;
use Mailkern\Ai\TenantAiSettings;
use Mailkern\Http\Response;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Logger;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeOpenRouter;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The platform operator's OpenRouter key for AI assist (#1880, slice S1), against a fake OpenRouter.
 *
 * - A tenant's own key always wins, also without a model, over its cap or refused; a tenant without one runs on the
 *   platform's key, model, region and privacy choice; a tenant that switched AI assist off has none on any key.
 * - The platform off, or without a key, a model or a shared cap, is as before #1880.
 * - The ceiling per tenant and the shared cap each stop a call before it is sent; each cap counts its own key's spend.
 * - Only platform operators read and change the setting. The key is sealed for the platform, and in no log or audit.
 */
final class PlatformAiKeyTest extends AppTestCase
{
    private const string MODEL = 'mistralai/mistral-small-2603';
    private const string PLATFORM_MODEL = 'google/gemini-3.8-flash';
    /** what the fake says each call cost, in micro-dollars */
    private const int COST = 123;

    private FakeOpenRouter $openRouter;
    /** @var resource */
    private $log;
    private string $platformKey;
    private string $ownKey;
    private Actor $operator;
    private Tenant $tenant;
    private string $secret;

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
        $this->secret = $this->key($this->tenant, [Scope::AI_USE], 'AI user')['secret'];
    }

    public function testATenantWithoutAKeyRunsOnThePlatformsKeyAndItsOwnKeyWins(): void
    {
        $this->platform(['region' => 'eu', 'zero_retention' => false]);
        self::assertSame(200, $this->ai()->status);
        $chat = $this->openRouter->chats[0];
        self::assertSame([$this->platformKey, 'eu', self::PLATFORM_MODEL, ['data_collection' => 'deny']], [$chat['key'], $chat['region'], $chat['request']['model'], $chat['request']['provider']]);
        self::assertSame([self::COST, 1, self::COST, 1], $this->usage($this->tenant));
        self::assertSame(self::COST, $this->settings()->spentIn('2026-12'));

        $this->own();
        self::assertSame(200, $this->ai()->status);
        $chat = $this->openRouter->chats[1];
        self::assertSame([$this->ownKey, 'global', self::MODEL, ['data_collection' => 'deny', 'zdr' => true]], [$chat['key'], $chat['region'], $chat['request']['model'], $chat['request']['provider']]);
        self::assertSame([2 * self::COST, 2, self::COST, 1], $this->usage($this->tenant), 'the total grows, the platform\'s part does not');
        self::assertSame(self::COST, $this->settings()->spentIn('2026-12'), 'nothing of the platform\'s is spent');

        $details = array_map(static fn (array $l): array => json_decode((string) $l['detail'], true, 4, JSON_THROW_ON_ERROR), $this->db->rows("SELECT detail FROM audit_events WHERE action = 'ai.summarize' ORDER BY id"));
        self::assertSame(['platform', null], array_map(static fn (array $d): ?string => $d['key'] ?? null, $details));
    }

    public function testATenantsOwnKeyIsNeverMovedOntoThePlatforms(): void
    {
        $this->platform();
        $this->own();
        // refused by OpenRouter: the tenant's status is marked, not the platform's
        $this->openRouter->chatAnswer = ['status' => 401, 'body' => ['error' => ['code' => 401, 'message' => 'No auth credentials found']], 'retry_after' => null];
        $refused = $this->ai();
        self::assertSame('provider_key', $refused->data()['code']);
        self::assertStringContainsString('your organisation\'s key. An admin', $refused->data()['detail']);
        self::assertSame(TenantAiSettings::ERROR_KEY, $this->db->value('SELECT last_error FROM tenant_ai_settings WHERE tenant_id = ?', [$this->tenant->id]));
        self::assertNull($this->settings()->lastError);
        $this->openRouter->chatAnswer = null;
        // over its own cap
        $this->db->execute('UPDATE tenant_ai_settings SET cap_micro_usd = 1 WHERE tenant_id = ?', [$this->tenant->id]);
        self::assertSame('cap_reached', $this->ai()->data()['code']);
        // without a model
        $this->db->execute("UPDATE tenant_ai_settings SET cap_micro_usd = 10000000, model = '' WHERE tenant_id = ?", [$this->tenant->id]);
        self::assertSame('ai_not_available', $this->ai()->data()['code']);
        self::assertSame([$this->ownKey], array_column($this->openRouter->chats, 'key'));
    }

    public function testATenantThatSwitchedAiOffHasNoneOnAnyKey(): void
    {
        $this->platform();
        $mailbox = $this->mailbox();
        self::assertNotNull($this->aiJmap()->capability($mailbox));
        $this->own();
        $this->db->execute('UPDATE tenant_ai_settings SET enabled = 0 WHERE tenant_id = ?', [$this->tenant->id]);
        foreach (['its own key', 'the platform\'s key'] as $on) {
            $r = $this->ai();
            self::assertSame([409, 'ai_not_available'], [$r->status, $r->data()['code']], $on);
            self::assertStringContainsString('switched off', $r->data()['detail'], $on);
            self::assertNull($this->aiJmap()->capability($mailbox), $on);
            self::assertFalse($this->available($mailbox), $on);
            $this->db->execute('UPDATE tenant_ai_settings SET key_sealed = NULL WHERE tenant_id = ?', [$this->tenant->id]);
        }
        self::assertSame([], $this->openRouter->chats);
        $other = $this->tenant('Other Co');
        self::assertSame(200, $this->ai($this->key($other, [Scope::AI_USE], 'AI user')['secret'])->status, 'another tenant\'s switch is its own');
    }

    public function testThePlatformOffOrIncompleteIsAsBefore(): void
    {
        $mailbox = $this->mailbox();
        $refused = function (string $case) use ($mailbox): void {
            $r = $this->ai();
            self::assertSame([409, 'ai_not_available'], [$r->status, $r->data()['code']], $case);
            self::assertStringContainsString('an owner can add an OpenRouter key', $r->data()['detail'], $case);
            self::assertNull($this->aiJmap()->capability($mailbox), $case);
            self::assertFalse($this->available($mailbox), $case);
        };
        $refused('never set');
        $set = $this->update(['key' => $this->platformKey, 'enabled' => true]);
        self::assertFalse($set->active());
        $refused('no model and no shared cap');
        self::assertFalse($this->update(['model' => self::PLATFORM_MODEL])->active());
        $refused('no shared cap: the operator decides what the platform pays');
        self::assertTrue($this->update(['monthly_cap_usd' => 50])->active());
        self::assertTrue($this->available($mailbox));
        self::assertFalse($this->update(['enabled' => false])->active());
        $refused('switched off');
        $this->update(['enabled' => true]);
        self::assertFalse($this->services->tenantAiService()->operatorDeleteKey($this->operator)->active());
        $refused('the key removed');
        self::assertSame([], $this->openRouter->chats);

        // a tenant with its own key does not notice any of it
        $this->own();
        self::assertSame(200, $this->ai()->status);
    }

    public function testTheCeilingPerTenantAndTheSharedCapStopACallBeforeItIsSent(): void
    {
        $this->platform();
        $other = $this->tenant('Other Co');
        $otherSecret = $this->key($other, [Scope::AI_USE], 'AI user')['secret'];
        self::assertSame(200, $this->ai()->status);

        // what the tenant spent on a key of its own does not count against the platform's ceiling, its platform part does
        $this->db->execute('UPDATE tenant_ai_usage SET spent_micro_usd = 50000000 WHERE tenant_id = ?', [$this->tenant->id]);
        self::assertSame(200, $this->ai()->status);
        $this->db->execute('UPDATE tenant_ai_usage SET platform_spent_micro_usd = 10000000 WHERE tenant_id = ?', [$this->tenant->id]);
        $r = $this->ai();
        self::assertSame([409, 'cap_reached', 'Your organisation\'s AI budget for this month is used up. It renews on 1 January.'], [$r->status, $r->data()['code'], $r->data()['detail']]);
        self::assertCount(2, $this->openRouter->chats);
        self::assertSame(200, $this->ai($otherSecret)->status, 'one tenant at its ceiling does not stop another');
        // and the platform's part does not count against a cap of the tenant's own
        $this->own();
        $this->db->execute('UPDATE tenant_ai_usage SET spent_micro_usd = 10000000 WHERE tenant_id = ?', [$this->tenant->id]);
        self::assertSame(200, $this->ai()->status);

        // the shared cap stops every tenant on the key, and none on its own
        $this->db->execute('UPDATE platform_ai_settings SET spent_micro_usd = 50000000 WHERE id = 1');
        $r = $this->ai($otherSecret);
        self::assertSame([409, 'cap_reached', 'The AI budget that the organisations on this mail service share is used up for this month. It renews on 1 January.'], [$r->status, $r->data()['code'], $r->data()['detail']]);
        self::assertCount(4, $this->openRouter->chats);
        self::assertSame(200, $this->ai()->status);

        // a new month starts both counts again
        $this->clock->set(new \DateTimeImmutable('2027-01-01 00:00:01', new \DateTimeZone('UTC')));
        self::assertSame(200, $this->ai($otherSecret)->status);
        self::assertSame(200, $this->ai($otherSecret)->status);
        self::assertSame([0, 2 * self::COST], [$this->settings()->spentIn('2026-12'), $this->settings()->spentIn('2027-01')]);
    }

    public function testAnErrorOnThePlatformsKeyMarksThePlatformAndNamesItsOperator(): void
    {
        $this->platform();
        foreach ([401 => [TenantAiSettings::ERROR_KEY, 'provider_key'], 402 => [TenantAiSettings::ERROR_CREDITS, 'provider_credits']] as $status => [$mark, $code]) {
            $this->openRouter->chatAnswer = ['status' => $status, 'body' => ['error' => ['code' => $status, 'message' => 'No']], 'retry_after' => null];
            $r = $this->ai();
            self::assertSame($code, $r->data()['code']);
            self::assertStringContainsString('The operator of this mail service can', $r->data()['detail']);
            self::assertStringNotContainsString('rganisation', $r->data()['detail']);
            self::assertSame($mark, $this->settings()->lastError);
        }
        self::assertNull($this->db->value('SELECT last_error FROM tenant_ai_settings WHERE tenant_id = ?', [$this->tenant->id]));
        self::assertNull($this->update(['key' => $this->platformKey])->lastError, 'a key set again clears it');
    }

    public function testTheStatementSaysTheOperatorPaysAndTheUsersOwnSwitchStays(): void
    {
        $this->platform();
        $mailbox = $this->mailbox();
        $cap = $this->aiJmap()->capability($mailbox);
        self::assertNotNull($cap);
        self::assertSame(self::PLATFORM_MODEL, $cap['model']);
        self::assertStringContainsString('The operator of this mail service chose the model and pays', $cap['statement']);
        self::assertStringNotContainsString('Your organisation', $cap['statement']);
        $type = fn (): ?string => $this->aiJmap()->call($mailbox, 'Ai/summarize', ['text' => 'Hello'])['error']['type'] ?? null;
        self::assertSame('noticeRequired', $type());
        $this->aiJmap()->call($mailbox, 'AiSettings/set', ['noticeSeen' => true, 'enabled' => false]);
        self::assertSame('aiNotAvailable', $type());
        self::assertSame([], $this->openRouter->chats);
        $this->aiJmap()->call($mailbox, 'AiSettings/set', ['enabled' => true]);
        self::assertNull($type());
        self::assertSame([$this->platformKey], array_column($this->openRouter->chats, 'key'));
    }

    public function testOnlyOperatorsChangeTheSettingAndTheKeyIsSealedAndNeverKeptInTheOpen(): void
    {
        $ai = $this->services->tenantAiService();
        $owner = $this->actorFor($this->member($this->tenant, 'owner', 'owner@example.com'));
        foreach ([
            fn () => $ai->operatorGet($owner),
            fn () => $ai->operatorUpdate($owner, 0, ['key' => $this->platformKey]),
            fn () => $ai->operatorDeleteKey($owner),
        ] as $call) {
            self::assertSame('operator_required', $this->refusal($call)->errorCode);
        }
        self::assertSame([], $this->openRouter->asked);
        self::assertSame('version_required', $this->refusal(fn () => $ai->operatorUpdate($this->operator, null, []))->errorCode);
        self::assertSame('validation_failed', $this->refusal(fn () => $ai->operatorUpdate($this->operator, 0, ['tenant_monthly_cap_usd' => 0, 'enabled' => 'yes']))->errorCode);
        self::assertSame('validation_failed', $this->refusal(fn () => $ai->operatorUpdate($this->operator, 0, ['key' => 'sk-or-v1-unknown-key']))->errorCode);
        self::assertSame('validation_failed', $this->refusal(fn () => $ai->operatorUpdate($this->operator, 0, ['model' => 'example/unknown']))->errorCode);
        self::assertSame(0, $ai->operatorGet($this->operator)->version, 'nothing refused is kept');

        $set = $this->platform(['tenant_monthly_cap_usd' => 5]);
        self::assertSame([true, 1, 50_000_000, 5_000_000], [$set->active(), $set->version, $set->capMicroUsd, $set->tenantCapMicroUsd]);
        $before = $ai->operatorUpdate($this->operator, 1, ['tenant_monthly_cap_usd' => 5]);
        self::assertSame(1, $before->version, 'the same again changes nothing');
        self::assertSame(200, $this->ai()->status);
        $sealed = (string) $this->db->value('SELECT key_sealed FROM platform_ai_settings WHERE id = 1');
        self::assertStringNotContainsString($this->platformKey, $sealed);
        self::assertSame($this->platformKey, $this->services->tenantSecret()->open(TenantAiService::AREA, TenantAiService::OPERATOR, TenantAiService::OPERATOR_PURPOSE, $sealed));
        try {
            $this->services->tenantSecret()->open(TenantAiService::AREA, $this->tenant->publicId, TenantAiService::PURPOSE, $sealed);
            self::fail('the platform\'s key opens as a tenant\'s');
        } catch (CryptoException) {
            self::addToAssertionCount(1);
        }
        self::assertFalse($ai->operatorDeleteKey($this->operator)->keySet);
        self::assertNull($this->db->value('SELECT key_sealed FROM platform_ai_settings WHERE id = 1'));
        $events = $this->db->rows("SELECT action, tenant_id, detail FROM audit_events WHERE action LIKE 'platform\\_ai.%' ORDER BY id");
        self::assertSame(
            ['platform_ai.enabled', 'platform_ai.model_changed', 'platform_ai.cap_changed', 'platform_ai.tenant_cap_changed', 'platform_ai.key_set', 'platform_ai.key_removed'],
            array_column($events, 'action'),
        );
        self::assertSame([null], array_values(array_unique(array_column($events, 'tenant_id'))), 'in the platform\'s log');
        rewind($this->log);
        $kept = stream_get_contents($this->log) . json_encode($this->db->rows('SELECT * FROM audit_events'), JSON_THROW_ON_ERROR) . print_r($set, true);
        self::assertStringNotContainsString($this->platformKey, $kept);
        self::assertStringNotContainsString($sealed, $kept);
    }

    /** @param array<string, mixed> $input */
    private function platform(array $input = []): PlatformAiSettings
    {
        $set = $this->update($input + ['enabled' => true, 'key' => $this->platformKey, 'model' => self::PLATFORM_MODEL, 'monthly_cap_usd' => 50]);
        self::assertTrue($set->active());
        return $set;
    }

    /** @param array<string, mixed> $input */
    private function update(array $input): PlatformAiSettings
    {
        return $this->services->tenantAiService()->operatorUpdate($this->operator, $this->settings()->version, $input);
    }

    private function settings(): PlatformAiSettings
    {
        return $this->services->tenantAiService()->operatorGet($this->operator);
    }

    /** The tenant sets a key of its own. */
    private function own(): void
    {
        $ai = $this->services->tenantAiService();
        $ai->update($this->key($this->tenant)['actor'], $this->tenant->publicId, $ai->forTenant($this->tenant->id)->version, ['key' => $this->ownKey, 'model' => self::MODEL]);
    }

    private function ai(?string $secret = null): Response
    {
        return $this->http('POST', '/v1/ai/summarize', $secret ?? $this->secret, ['text' => 'Does Thursday work?']);
    }

    /** As the internal API builds it for mk-mail. */
    private function aiJmap(): AiJmap
    {
        return new AiJmap($this->db, $this->services->assistService(), $this->services->mailboxAiService());
    }

    /** A mailbox of the tenant, as it signs in over JMAP. */
    private function mailbox(): Actor
    {
        $directory = $this->services->mailDirectory();
        $directory->addDomain($this->tenant, 'mail.example.com', Actor::system());
        $m = $directory->addMailbox($this->tenant, 'one@mail.example.com', 'mailbox-password-0123456789', Actor::system(), 5_000_000, null, ['imap', 'smtp', 'jmap']);
        return Actor::mailbox($m->id, $m->publicId, $m->address, $this->tenant->id, $this->tenant->publicId);
    }

    /** Whether the mailbox's page says its tenant has AI assist. */
    private function available(Actor $mailbox): bool
    {
        return $this->services->mailboxAiService()->get($this->operator, $this->tenant->publicId, (string) $mailbox->publicId)['tenant_ai_available'];
    }

    /** @return array{0: int, 1: int, 2: int, 3: int} spent, actions, and the platform's part of both */
    private function usage(Tenant $tenant): array
    {
        $row = $this->db->row('SELECT * FROM tenant_ai_usage WHERE tenant_id = ? AND month = ?', [$tenant->id, '2026-12']);
        self::assertNotNull($row);
        return [(int) $row['spent_micro_usd'], (int) $row['actions'], (int) $row['platform_spent_micro_usd'], (int) $row['platform_actions']];
    }

    private function refusal(callable $call): Failure
    {
        try {
            $call();
        } catch (Failure $f) {
            return $f;
        }
        self::fail('not refused');
    }
}
