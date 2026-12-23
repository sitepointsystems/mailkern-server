<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\MailServer\MailboxUsage;
use Mailkern\MailServer\MailChanges;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;

/**
 * "Apply the default to mailboxes without a quota" (#1550 S6): mailboxes.apply_default_quota and its preview. The
 * preview's count is what the action changes; key by key, as at create; a mailbox with its own quota, a deleted one and
 * another tenant's are left alone; one audit event with the count, and one tenant.changed in the change feed.
 */
final class DefaultQuotaApplyTest extends AppTestCase
{
    private FakeMailboxData $mail;

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeMailboxData();
        $this->services->useMailboxData($this->mail);
    }

    /** @return array{0: Tenant, 1: string} the tenant, with mailboxes in every state, and a mailboxes:write key */
    private function seed(): array
    {
        $tenant = $this->tenant('Acme');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'acme.example', Actor::system());
        $directory->addMailbox($tenant, 'open@acme.example', 'mailkern-mailbox-password', Actor::system());
        $directory->addMailbox($tenant, 'zero@acme.example', 'mailkern-mailbox-password', Actor::system(), 0, 0);
        $directory->addMailbox($tenant, 'own@acme.example', 'mailkern-mailbox-password', Actor::system(), 1 << 30, 500);
        $directory->addMailbox($tenant, 'half@acme.example', 'mailkern-mailbox-password', Actor::system(), 1 << 30, null);
        $directory->addMailbox($tenant, 'gone@acme.example', 'mailkern-mailbox-password', Actor::system());
        $gone = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['gone@acme.example']);
        $this->services->mailboxService()->delete($this->operatorActor(), $tenant->publicId, $gone);
        $this->services->sharedMailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'team@acme.example']);

        $other = $this->tenant('Other');
        $directory->addDomain($other, 'other.example', Actor::system());
        $directory->addMailbox($other, 'inbox@other.example', 'mailkern-mailbox-password', Actor::system());

        $key = $this->key($tenant, [Scope::MAILBOXES_READ, Scope::MAILBOXES_WRITE], 'Mailbox key')['secret'];
        $set = $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/mail-defaults", $key, ['quota' => ['bytes' => 10 << 30, 'messages' => 50_000]]);
        self::assertSame(200, $set->status, $set->body);
        return [$tenant, $key];
    }

    /** @return array{0: ?int, 1: ?int} */
    private function quota(string $address): array
    {
        $row = $this->db->row('SELECT quota_bytes, quota_messages FROM mailboxes WHERE address = ?', [$address]) ?? self::fail("no $address");
        return [$row['quota_bytes'] === null ? null : (int) $row['quota_bytes'], $row['quota_messages'] === null ? null : (int) $row['quota_messages']];
    }

    public function testThePreviewCountsWhatTheActionChangesKeyByKey(): void
    {
        [$tenant, $key] = $this->seed();
        $base = "/v1/tenants/{$tenant->publicId}/mail-defaults/apply";
        $before = array_column($this->db->rows('SELECT address, version FROM mailboxes'), 'version', 'address');

        $preview = $this->http('POST', "$base/preview", $key);
        self::assertSame(200, $preview->status, $preview->body);
        $this->assertMatchesResponseSchema('mailboxes.apply_default_quota_preview', 200, $preview->data());
        self::assertSame(['bytes' => 10 << 30, 'messages' => 50_000], $preview->data()['quota']);
        self::assertSame(4, $preview->data()['mailboxes'], 'open, zero, half and the shared mailbox; not own, gone or another tenant\'s');
        self::assertSame($before, array_column($this->db->rows('SELECT address, version FROM mailboxes'), 'version', 'address'), 'the preview changes nothing');

        $applied = $this->http('POST', $base, $key);
        self::assertSame(200, $applied->status, $applied->body);
        $this->assertMatchesResponseSchema('mailboxes.apply_default_quota', 200, $applied->data());
        self::assertSame($preview->data()['mailboxes'], $applied->data()['mailboxes'], 'the preview count is what changes');

        self::assertSame([10 << 30, 50_000], $this->quota('open@acme.example'));
        self::assertSame([10 << 30, 50_000], $this->quota('zero@acme.example'), '0 is no quota too');
        self::assertSame([10 << 30, 50_000], $this->quota('team@acme.example'), 'a shared mailbox too');
        self::assertSame([1 << 30, 50_000], $this->quota('half@acme.example'), 'key by key: its own byte quota stays');
        self::assertSame([1 << 30, 500], $this->quota('own@acme.example'), 'its own quota stays');
        self::assertSame([null, null], $this->quota('gone@acme.example'), 'a deleted mailbox is left alone');
        self::assertSame([null, null], $this->quota('inbox@other.example'), 'another tenant is left alone');
        $after = array_column($this->db->rows('SELECT address, version FROM mailboxes'), 'version', 'address');
        self::assertSame($before['own@acme.example'], $after['own@acme.example']);
        self::assertGreaterThan($before['open@acme.example'], $after['open@acme.example'], 'a changed mailbox moves on a version, so an edit made from before fails');

        $audit = $this->db->rows("SELECT target_type, target_public_id, detail FROM audit_events WHERE action = 'mailbox.default_quota_applied' AND tenant_id = ?", [$tenant->id]);
        self::assertCount(1, $audit, 'audited once');
        self::assertSame(['tenant', $tenant->publicId], [$audit[0]['target_type'], $audit[0]['target_public_id']]);
        self::assertSame(['quota' => ['bytes' => 10 << 30, 'messages' => 50_000], 'mailboxes' => 4], json_decode((string) $audit[0]['detail'], true));
        $store = (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenant->id]);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM mail_changes WHERE kind = ? AND tenant_store_id = ?', [MailChanges::TENANT_CHANGED, $store]), 'mk-mail drops its cached answers for the tenant');

        // again: nothing left to change, nothing audited
        self::assertSame(0, $this->http('POST', "$base/preview", $key)->data()['mailboxes']);
        self::assertSame(0, $this->http('POST', $base, $key)->data()['mailboxes']);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'mailbox.default_quota_applied'"));
    }

    public function testADefaultOnOneKeyFillsThatKeyOnly(): void
    {
        [$tenant, $key] = $this->seed();
        $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/mail-defaults", $key, ['quota' => ['bytes' => null]]);
        self::assertSame(4, $this->http('POST', "/v1/tenants/{$tenant->publicId}/mail-defaults/apply/preview", $key)->data()['mailboxes'], 'open, zero, half and team have no message quota');
        self::assertSame(4, $this->http('POST', "/v1/tenants/{$tenant->publicId}/mail-defaults/apply", $key)->data()['mailboxes']);
        self::assertSame([null, 50_000], $this->quota('open@acme.example'));
        self::assertSame([1 << 30, 50_000], $this->quota('half@acme.example'));
    }

    public function testThePreviewNamesTheMailboxesAlreadyOverTheNewQuota(): void
    {
        [$tenant, $key] = $this->seed();
        $stores = array_map('strval', array_column($this->db->rows('SELECT address, store_id FROM mailboxes WHERE tenant_id = ?', [$tenant->id]), 'store_id', 'address'));
        $this->mail->answer(MailboxUsage::CALL, 200, ['usage' => [
            $stores['open@acme.example'] => ['bytes' => (10 << 30) + 1, 'messages' => 10],
            $stores['zero@acme.example'] => ['bytes' => 5, 'messages' => 1],
            $stores['half@acme.example'] => ['bytes' => 2 << 30, 'messages' => 60_000],
            $stores['team@acme.example'] => ['bytes' => 10 << 30, 'messages' => 50_000],
        ]]);
        $preview = $this->http('POST', "/v1/tenants/{$tenant->publicId}/mail-defaults/apply/preview", $key);
        $this->assertMatchesResponseSchema('mailboxes.apply_default_quota_preview', 200, $preview->data());
        self::assertTrue($preview->data()['usage_known']);
        self::assertSame(2, $preview->data()['over_count']);
        // half is over its own byte quota already, which this does not change: it is over the new message quota
        self::assertSame(['half@acme.example', 'open@acme.example'], array_column($preview->data()['over'], 'address'), 'at the quota is not over it');
        self::assertSame(['bytes' => (10 << 30) + 1, 'messages' => 10], $preview->data()['over'][1]['usage']);
        self::assertFalse($preview->data()['over'][1]['shared']);
        $asked = $this->mail->usageCalls[0][1]['mailbox_store_ids'];
        sort($asked);
        $want = [$stores['half@acme.example'], $stores['open@acme.example'], $stores['team@acme.example'], $stores['zero@acme.example']];
        sort($want);
        self::assertSame($want, $asked, 'only the mailboxes that would change are asked for');

        // the mail server away: the count still, the over list not known
        $this->mail->fail = true;
        $away = $this->http('POST', "/v1/tenants/{$tenant->publicId}/mail-defaults/apply/preview", $key);
        self::assertSame(200, $away->status, $away->body);
        self::assertSame([4, 0, false], [$away->data()['mailboxes'], $away->data()['over_count'], $away->data()['usage_known']]);
    }

    public function testWhoMayAndWithoutADefault(): void
    {
        $tenant = $this->tenant('Bare');
        $key = $this->key($tenant, [Scope::MAILBOXES_READ, Scope::MAILBOXES_WRITE])['secret'];
        foreach (['/preview' => 'Elsewhere A', '' => 'Elsewhere B'] as $end => $otherName) {
            $none = $this->http('POST', "/v1/tenants/{$tenant->publicId}/mail-defaults/apply$end", $key);
            self::assertSame([409, 'no_default_quota'], [$none->status, $none->data()['code'] ?? null], $none->body);
            $read = $this->http('POST', "/v1/tenants/{$tenant->publicId}/mail-defaults/apply$end", $this->key($tenant, [Scope::MAILBOXES_READ])['secret']);
            self::assertSame(403, $read->status, 'mailboxes:write');
            $other = $this->tenant($otherName);
            self::assertSame(404, $this->http('POST', "/v1/tenants/{$other->publicId}/mail-defaults/apply$end", $key)->status, 'another tenant is out of reach');
        }

        [$acme] = $this->seed();
        $owner = $this->actorFor($this->member($acme, 'owner', 'owner@example.com'));
        $tool = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'mailboxes_apply_default_quota', 'arguments' => ['tenant' => $acme->publicId]]], $owner);
        self::assertStringContainsString('default_quota_applied', (string) json_encode($tool));
        self::assertSame([10 << 30, 50_000], $this->quota('open@acme.example'));
    }
}
