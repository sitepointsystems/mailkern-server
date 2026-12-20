<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;

/**
 * The tenant's default mailbox quota and its total storage cap (#1550, slices S1 and S2): the two limits keys, who
 * sets them, the owners' mail defaults, the default copied at create, a single quota above the cap refused, and the
 * cap in the answer mk-mail gets.
 */
final class TenantStorageCapTest extends AppTestCase
{
    public function testTheCapIsSetByOperatorsAndParentsAndKeptWhenLeftOut(): void
    {
        $parent = $this->tenant('Parent');
        $updated = $this->services->tenantService()->update($this->operatorActor(), $parent->publicId, $parent->version, ['limits' => ['mail_storage_bytes' => 50 << 30, 'mail_storage_messages' => 1_000_000]]);
        self::assertSame(50 << 30, $updated->toApi()['limits']['mail_storage_bytes']);
        self::assertSame(1_000_000, $updated->toApi()['limits']['mail_storage_messages']);
        foreach ([['mail_storage_bytes' => (1 << 20) - 1], ['mail_storage_bytes' => (1 << 50) + 1], ['mail_storage_messages' => 0], ['mail_storage_messages' => 1_000_000_001], ['mail_storage_bytes' => '5']] as $bad) {
            $this->assertRefused(fn () => $this->services->tenantService()->update($this->operatorActor(), $parent->publicId, $updated->version, ['limits' => $bad]), 422, 'validation_failed');
        }
        // an older client that sends daily_messages only keeps the cap
        $kept = $this->services->tenantService()->update($this->operatorActor(), $parent->publicId, $updated->version, ['limits' => ['daily_messages' => 10]]);
        self::assertSame(['daily_messages' => 10, 'quarantine_bytes' => null, 'mail_storage_bytes' => 50 << 30, 'mail_storage_messages' => 1_000_000], $kept->toApi()['limits']);
        // null clears it
        $cleared = $this->services->tenantService()->update($this->operatorActor(), $parent->publicId, $kept->version, ['limits' => ['mail_storage_bytes' => null]]);
        self::assertNull($cleared->toApi()['limits']['mail_storage_bytes']);
        self::assertSame(1_000_000, $cleared->toApi()['limits']['mail_storage_messages']);

        // a parent sets its child's cap; the child's own key cannot reach tenants.update at all
        $secret = $this->key($parent, [Scope::TENANTS_READ, Scope::TENANTS_WRITE], 'Parent key')['secret'];
        $created = $this->http('POST', "/v1/tenants/{$parent->publicId}/children", $secret, ['name' => 'Child', 'limits' => ['mail_storage_bytes' => 2 << 30]]);
        self::assertSame(201, $created->status, $created->body);
        self::assertSame(2 << 30, $created->data()['limits']['mail_storage_bytes']);
        $child = $this->services->tenantRepository()->find((string) $created->data()['id']) ?? self::fail('no child');
        $raised = $this->http('PATCH', "/v1/tenants/{$parent->publicId}/children/{$child->publicId}", $secret, ['limits' => ['mail_storage_bytes' => 4 << 30]], ['If-Match' => '"v' . $child->version . '"']);
        self::assertSame(200, $raised->status, $raised->body);
        self::assertSame(4 << 30, $raised->data()['limits']['mail_storage_bytes']);
        $childKey = $this->key($child, [Scope::TENANTS_READ, Scope::TENANTS_WRITE], 'Child key')['secret'];
        $own = $this->http('PATCH', "/v1/tenants/{$child->publicId}", $childKey, ['limits' => ['mail_storage_bytes' => 8 << 30]], ['If-Match' => '"v' . ($child->version + 1) . '"']);
        self::assertContains($own->status, [403, 404], 'a child cannot raise its own cap: ' . $own->body);

        // an older reader of limits that knows daily_messages only is not disturbed by the new keys
        $stored = json_decode((string) $this->db->value('SELECT limits FROM tenants WHERE id = ?', [$child->id]), true);
        self::assertIsArray($stored);
        self::assertSame(['daily_messages' => null], array_intersect_key($stored, ['daily_messages' => true]));
    }

    public function testTheOwnersDefaultIsCopiedAtCreateAndNeverIntoExistingMailboxes(): void
    {
        $tenant = $this->tenant('Acme');
        $this->services->mailDirectory()->addDomain($tenant, 'acme.example', Actor::system());
        $before = $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'before@acme.example', 'password' => 'mailkern-first-password']);
        self::assertNull($before->quotaBytes);

        $key = $this->key($tenant, [Scope::MAILBOXES_READ, Scope::MAILBOXES_WRITE], 'Mailbox key')['secret'];
        $set = $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/mail-defaults", $key, ['quota' => ['bytes' => 10 << 30, 'messages' => 50_000]]);
        self::assertSame(200, $set->status, $set->body);
        $this->assertMatchesResponseSchema('tenants.mail_defaults_update', 200, $set->data());
        self::assertSame(['bytes' => 10 << 30, 'messages' => 50_000], $set->data()['mail_default_quota']);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'tenant.mail_defaults_changed' AND tenant_id = ?", [$tenant->id]));
        $readOnly = $this->key($tenant, [Scope::MAILBOXES_READ], 'Read key')['secret'];
        self::assertSame(403, $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/mail-defaults", $readOnly, ['quota' => ['bytes' => 1]])->status);
        $tooBig = $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/mail-defaults", $key, ['quota' => ['bytes' => (1 << 40) + 1]]);
        self::assertSame(422, $tooBig->status, $tooBig->body);

        $mailboxes = $this->services->mailboxService();
        $defaulted = $mailboxes->create($this->operatorActor(), $tenant->publicId, ['address' => 'new@acme.example', 'password' => 'mailkern-first-password']);
        self::assertSame([10 << 30, 50_000], [$defaulted->quotaBytes, $defaulted->quotaMessages], 'left out: the default');
        $none = $mailboxes->create($this->operatorActor(), $tenant->publicId, ['address' => 'none@acme.example', 'password' => 'mailkern-first-password', 'quota' => ['bytes' => null, 'messages' => 0]]);
        self::assertSame([null, null], [$none->quotaBytes, $none->quotaMessages], 'null and 0 still mean no limit');
        $half = $mailboxes->create($this->operatorActor(), $tenant->publicId, ['address' => 'half@acme.example', 'password' => 'mailkern-first-password', 'quota' => ['bytes' => 1 << 30]]);
        self::assertSame([1 << 30, 50_000], [$half->quotaBytes, $half->quotaMessages], 'key by key');
        $shared = $this->services->sharedMailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'team@acme.example']);
        self::assertSame([10 << 30, 50_000], [$shared->quotaBytes, $shared->quotaMessages], 'a shared mailbox follows the same rule');

        // changing the default changes no mailbox that exists
        $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/mail-defaults", $key, ['quota' => ['bytes' => null]]);
        $quotas = fn (string $address): array => array_map(static fn ($v): ?int => $v === null ? null : (int) $v, $this->db->row('SELECT quota_bytes, quota_messages FROM mailboxes WHERE address = ?', [$address]) ?? []);
        self::assertSame(['quota_bytes' => 10 << 30, 'quota_messages' => 50_000], $quotas('new@acme.example'));
        self::assertSame(['quota_bytes' => null, 'quota_messages' => null], $quotas('before@acme.example'));
    }

    public function testAQuotaAboveTheCapIsRefusedAndTheCapReachesTheMailServer(): void
    {
        $tenant = $this->tenant('Acme');
        $tenant = $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, $tenant->version, ['limits' => ['mail_storage_bytes' => 5 << 30]]);
        $this->services->mailDirectory()->addDomain($tenant, 'acme.example', Actor::system());
        $mailboxes = $this->services->mailboxService();
        $this->assertRefused(fn () => $mailboxes->create($this->operatorActor(), $tenant->publicId, ['address' => 'big@acme.example', 'password' => 'mailkern-first-password', 'quota' => ['bytes' => 6 << 30]]), 422, 'validation_failed');
        // overcommit: two quotas of 4 GiB under a cap of 5 GiB are fine
        $mailboxes->create($this->operatorActor(), $tenant->publicId, ['address' => 'one@acme.example', 'password' => 'mailkern-first-password', 'quota' => ['bytes' => 4 << 30]]);
        $two = $mailboxes->create($this->operatorActor(), $tenant->publicId, ['address' => 'two@acme.example', 'password' => 'mailkern-first-password', 'quota' => ['bytes' => 4 << 30]]);
        $this->assertRefused(fn () => $mailboxes->update($this->operatorActor(), $tenant->publicId, $two->publicId, $two->version, ['quota' => ['bytes' => 6 << 30]]), 422, 'validation_failed');
        $key = $this->key($tenant, [Scope::MAILBOXES_WRITE], 'Mailbox key')['secret'];
        $default = $this->http('PATCH', "/v1/tenants/{$tenant->publicId}/mail-defaults", $key, ['quota' => ['bytes' => 6 << 30]]);
        self::assertSame([422, 'above_tenant_cap'], [$default->status, $default->data()['errors'][0]['code'] ?? $default->data()['code'] ?? null], $default->body);

        $answer = $this->services->mailDirectory()->recipient('one@acme.example')?->toInternal()['tenant_storage'];
        self::assertSame(['bytes' => 5 << 30, 'messages' => 0], $answer);
        $other = $this->tenant('Other');
        $this->services->mailDirectory()->addDomain($other, 'other.example', Actor::system());
        $this->services->mailDirectory()->addMailbox($other, 'inbox@other.example', 'mailkern-mailbox-password', Actor::system());
        self::assertSame(['bytes' => 0, 'messages' => 0], $this->services->mailDirectory()->recipient('inbox@other.example')?->toInternal()['tenant_storage'], 'no cap: 0');
        self::assertSame(Tenant::STORAGE_CAP_BYTES_MAX, 1 << 50);
    }
}
