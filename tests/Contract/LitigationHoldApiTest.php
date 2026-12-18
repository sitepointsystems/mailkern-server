<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Retention\LitigationHold;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Support\AppTestCase;

/**
 * M8.3 (work item #468): the litigation hold on a mailbox, a shared mailbox and every mailbox of a tenant, over HTTP and
 * MCP. Placed with a reason only, shown on the resource, an audit event for each change, and while it is on the
 * mailbox, shared mailbox or tenant cannot be erased.
 */
final class LitigationHoldApiTest extends AppTestCase
{
    private const string MAILBOX_PASSWORD = 'mailkern-first-password';

    /** @return list<string> the tenant's audit actions, oldest first */
    private function actions(int $tenantId): array
    {
        return array_map('strval', $this->db->column('SELECT action FROM audit_events WHERE tenant_id = ? ORDER BY id', [$tenantId]));
    }

    public function testAMailboxOnHold(): void
    {
        $tenant = $this->tenant('Hold Co');
        $secret = $this->key($tenant, Scope::ALL, 'Hold key')['secret'];
        $actor = $this->operatorActor();
        $this->services->mailDomainService()->create($actor, $tenant->publicId, ['domain' => 'mail.example.com']);
        $mailbox = $this->services->mailboxService()->create($actor, $tenant->publicId, ['address' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD]);
        $path = "/v1/tenants/{$tenant->publicId}/mailboxes/{$mailbox->publicId}";

        $get = $this->http('GET', $path, $secret);
        self::assertSame(['on' => false, 'since' => null, 'reason' => null, 'by' => null, 'placed_from' => null], $get->data()['litigation_hold']);
        $this->assertMatchesResponseSchema('mailboxes.get', 200, $get->data());

        // a hold needs its reason, and takes nothing but on and reason
        foreach ([
            ['on' => true],
            ['on' => true, 'reason' => '   '],
            ['on' => true, 'reason' => str_repeat('x', 256)],
            ['on' => true, 'reason' => "two\nlines"],
            ['on' => 'yes', 'reason' => 'Matter 1'],
            ['reason' => 'Matter 1'],
            ['on' => true, 'reason' => 'Matter 1', 'until' => '2027-01-01'],
            [true],
        ] as $bad) {
            $r = $this->http('PATCH', $path, $secret, ['litigation_hold' => $bad], ['If-Match' => '"v1"']);
            self::assertSame(422, $r->status, json_encode($bad) . ' ' . $r->body);
            $this->assertMatchesResponseSchema('mailboxes.update', 422, $r->data());
        }

        $placed = $this->http('PATCH', $path, $secret, ['litigation_hold' => ['on' => true, 'reason' => ' Matter 2026-14 ']], ['If-Match' => '"v1"']);
        self::assertSame(200, $placed->status, $placed->body);
        $this->assertMatchesResponseSchema('mailboxes.update', 200, $placed->data());
        $hold = $placed->data()['litigation_hold'];
        self::assertSame([true, 'Matter 2026-14'], [$hold['on'], $hold['reason']], $placed->body);
        self::assertStringStartsWith('Hold key', (string) $hold['by']);
        self::assertNotNull($hold['since']);
        self::assertSame('tenant', $hold['placed_from'], 'the tenant\'s own key');
        self::assertSame('mailbox.hold_placed', $this->actions($tenant->id)[array_key_last($this->actions($tenant->id))]);

        // the same reason again changes nothing; a new one is hold_updated and keeps since
        $version = $placed->data()['version'];
        $same = $this->http('PATCH', $path, $secret, ['litigation_hold' => ['on' => true, 'reason' => 'Matter 2026-14']], ['If-Match' => "\"v$version\""]);
        self::assertSame([200, $version], [$same->status, $same->data()['version']], $same->body);
        $updated = $this->http('PATCH', $path, $secret, ['litigation_hold' => ['on' => true, 'reason' => 'Matter 2026-15']], ['If-Match' => "\"v$version\""]);
        self::assertSame([200, 'Matter 2026-15', $hold['since']], [$updated->status, $updated->data()['litigation_hold']['reason'], $updated->data()['litigation_hold']['since']], $updated->body);
        self::assertContains('mailbox.hold_updated', $this->actions($tenant->id));

        // on hold, it cannot be erased: the preview names the hold and gives no token, the erase is 409
        self::assertSame(200, $this->http('DELETE', $path, $secret)->status);
        $preview = $this->http('POST', "$path/permanent-delete/preview", $secret);
        self::assertSame(200, $preview->status, $preview->body);
        $this->assertMatchesResponseSchema('mailboxes.permanent_delete_preview', 200, $preview->data());
        self::assertSame(['litigation_hold'], array_column($preview->data()['blocked_by'], 'type'));
        self::assertNull($preview->data()['confirm_token']);
        $erase = $this->http('DELETE', "$path/permanent", $secret, null, ['Mailkern-Confirm' => 'x']);
        self::assertSame([409, 'blocked'], [$erase->status, $erase->data()['code'] ?? null], $erase->body);

        // lifted (after a restore: a deleted mailbox is not edited), with the old reason in the form's box: it can go
        self::assertSame(200, $this->http('POST', "$path/restore", $secret)->status);
        $version = $this->http('GET', $path, $secret)->data()['version'];
        // #969: placed by the tenant's own key, a top-level tenant: neither it nor its owner may lift it, only an operator
        $own = $this->http('PATCH', $path, $secret, ['litigation_hold' => ['on' => false, 'confirm' => 'one@mail.example.com']], ['If-Match' => "\"v$version\""]);
        self::assertSame([403, 'hold_lift_level'], [$own->status, $own->data()['code'] ?? null], $own->body);
        self::assertStringContainsString('platform operator', (string) ($own->data()['detail'] ?? ''));
        $owner = $this->signIn($this->member($tenant, 'owner'));
        self::assertSame(403, $this->httpAs($owner, 'PATCH', $path, ['litigation_hold' => ['on' => false, 'confirm' => 'one@mail.example.com']], ['If-Match' => "\"v$version\""])->status);
        // the operator types the address, case aside; without it, or with another, the hold stays
        $op = $this->operatorSession();
        foreach ([null, 'two@mail.example.com'] as $wrong) {
            $r = $this->httpAs($op, 'PATCH', $path, ['litigation_hold' => ['on' => false, 'confirm' => $wrong]], ['If-Match' => "\"v$version\""]);
            self::assertSame([422, 'confirm_mismatch'], [$r->status, $r->data()['errors'][0]['code'] ?? null], $r->body);
            $this->assertMatchesResponseSchema('mailboxes.update', 422, $r->data());
        }
        self::assertNotNull($this->http('GET', $path, $secret)->data()['litigation_hold']['since']);
        $lifted = $this->httpAs($op, 'PATCH', $path, ['litigation_hold' => ['on' => false, 'reason' => 'Matter 2026-15', 'confirm' => ' One@Mail.example.com ']], ['If-Match' => "\"v$version\""]);
        self::assertSame([200, ['on' => false, 'since' => null, 'reason' => null, 'by' => null, 'placed_from' => null]], [$lifted->status, $lifted->data()['litigation_hold']], $lifted->body);
        self::assertContains('mailbox.hold_removed', $this->actions($tenant->id));
        $this->http('DELETE', $path, $secret);
        $preview = $this->http('POST', "$path/permanent-delete/preview", $secret);
        self::assertSame([], $preview->data()['blocked_by']);
        self::assertSame(204, $this->http('DELETE', "$path/permanent", $secret, null, ['Mailkern-Confirm' => (string) $preview->data()['confirm_token']])->status);
    }

    public function testASharedMailboxOnHoldOverMcp(): void
    {
        $tenant = $this->tenant('Shared Co');
        $actor = $this->operatorActor();
        $this->services->mailDomainService()->create($actor, $tenant->publicId, ['domain' => 'mail.example.com']);
        $shared = $this->services->sharedMailboxService()->create($actor, $tenant->publicId, ['address' => 'team@mail.example.com']);
        $keyActor = $this->key($tenant, Scope::ALL, 'MCP key')['actor'];
        $call = fn (string $tool, array $args): array => json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $tool, 'arguments' => $args]], $keyActor), JSON_THROW_ON_ERROR), true)['result'];

        $placed = $call('shared_mailboxes_update', ['tenant' => $tenant->publicId, 'shared_mailbox' => $shared->publicId, 'version' => 1, 'litigation_hold' => ['on' => true, 'reason' => 'Matter 9']]);
        self::assertFalse($placed['isError'] ?? false, json_encode($placed));
        self::assertTrue($placed['structuredContent']['litigation_hold']['on']);
        self::assertContains('shared_mailbox.hold_placed', $this->actions($tenant->id));
        self::assertNotContains('shared_mailbox.updated', $this->actions($tenant->id), 'the hold is its own event');

        $this->services->sharedMailboxService()->delete($actor, $tenant->publicId, $shared->publicId);
        $preview = $this->services->sharedMailboxService()->previewHardDelete($actor, $tenant->publicId, $shared->publicId);
        self::assertSame(['litigation_hold'], array_column($preview['blocked_by'], 'type'));
        $this->assertRefused(fn () => $this->services->sharedMailboxService()->hardDelete($actor, $tenant->publicId, $shared->publicId, 'x'), 409, 'blocked');
    }

    public function testATenantWideHold(): void
    {
        $tenant = $this->tenant('Whole Co');
        $actor = $this->operatorActor();
        $this->services->mailDomainService()->create($actor, $tenant->publicId, ['domain' => 'mail.example.com']);
        $mailbox = $this->services->mailboxService()->create($actor, $tenant->publicId, ['address' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD]);

        $op = $this->operatorSession();
        $missing = $this->httpAs($op, 'PATCH', "/v1/tenants/{$tenant->publicId}", ['litigation_hold' => ['on' => true]], ['If-Match' => '"v1"']);
        self::assertSame(422, $missing->status, $missing->body);
        $placed = $this->httpAs($op, 'PATCH', "/v1/tenants/{$tenant->publicId}", ['litigation_hold' => ['on' => true, 'reason' => 'Regulator request 3']], ['If-Match' => '"v1"']);
        self::assertSame(200, $placed->status, $placed->body);
        $this->assertMatchesResponseSchema('tenants.update', 200, $placed->data());
        self::assertSame([true, 'Regulator request 3'], [$placed->data()['litigation_hold']['on'], $placed->data()['litigation_hold']['reason']]);
        self::assertContains('tenant.mail_hold_placed', $this->actions($tenant->id));

        // every mailbox of it is held: neither a mailbox nor the tenant can be erased
        $this->services->mailboxService()->delete($actor, $tenant->publicId, $mailbox->publicId);
        $plan = $this->services->mailboxService()->previewHardDelete($actor, $tenant->publicId, $mailbox->publicId);
        self::assertSame(['litigation_hold'], array_column($plan['blocked_by'], 'type'));
        $this->services->tenantService()->delete($actor, $tenant->publicId);
        $tenantPlan = $this->services->tenantService()->previewHardDelete($actor, $tenant->publicId);
        self::assertContains('litigation_hold', array_column($tenantPlan['blocked_by'], 'type'));
        $this->assertRefused(fn () => $this->services->tenantService()->hardDelete($actor, $tenant->publicId, 'x'), 409, 'blocked');
        $this->services->tenantService()->restore($actor, $tenant->publicId);

        $now = $this->services->tenantService()->get($actor, $tenant->publicId);
        $this->assertRefused(fn () => $this->services->tenantService()->update($actor, $tenant->publicId, $now->version, ['litigation_hold' => ['on' => false]]), 422, 'validation_failed');
        $lifted = $this->services->tenantService()->update($actor, $tenant->publicId, $now->version, ['litigation_hold' => ['on' => false, 'confirm' => 'whole co']]);
        self::assertFalse($lifted->onHold());
        self::assertContains('tenant.mail_hold_removed', $this->actions($tenant->id));
        self::assertSame([], $this->services->mailboxService()->previewHardDelete($actor, $tenant->publicId, $mailbox->publicId)['blocked_by']);

        // a mailbox on hold blocks erasing its tenant too
        $this->services->mailboxService()->restore($actor, $tenant->publicId, $mailbox->publicId);
        $fresh = $this->services->mailboxService()->get($actor, $tenant->publicId, $mailbox->publicId);
        $this->services->mailboxService()->update($actor, $tenant->publicId, $mailbox->publicId, $fresh->version, ['litigation_hold' => ['on' => true, 'reason' => 'Matter 4']]);
        $this->services->tenantService()->delete($actor, $tenant->publicId);
        $tenantPlan = $this->services->tenantService()->previewHardDelete($actor, $tenant->publicId);
        self::assertSame([1], array_column(array_filter($tenantPlan['blocked_by'], static fn (array $b): bool => $b['type'] === 'litigation_hold'), 'count'));
    }

    /**
     * #969: in a child tenant, a hold its own people placed is lifted by the managing tenant; one the managing tenant
     * placed, on a mailbox or on the whole child, only by a platform operator. A parent's hold does not cover the child.
     */
    public function testWhoMayLiftAHoldInAChildTenant(): void
    {
        $parent = $this->tenant('Parent Co');
        $op = $this->operatorActor();
        $child = $this->services->tenantService()->createChild($op, $parent->publicId, ['name' => 'Customer One']);
        $this->services->mailDomainService()->create($op, $child->publicId, ['domain' => 'mail.example.com']);
        $mailbox = $this->services->mailboxService()->create($op, $child->publicId, ['address' => 'one@mail.example.com', 'password' => self::MAILBOX_PASSWORD]);
        $childKey = $this->key($child, Scope::ALL, 'Child key')['actor'];
        $parentKey = $this->key($parent, Scope::ALL, 'Parent key')['actor'];
        $parentMember = $this->actorFor($this->member($parent, 'owner'));
        $boxes = $this->services->mailboxService();
        $place = fn ($who) => $boxes->update($who, $child->publicId, $mailbox->publicId, $boxes->get($op, $child->publicId, $mailbox->publicId)->version, ['litigation_hold' => ['on' => true, 'reason' => 'Matter 7']]);
        $lift = fn ($who) => $boxes->update($who, $child->publicId, $mailbox->publicId, $boxes->get($op, $child->publicId, $mailbox->publicId)->version, ['litigation_hold' => ['on' => false, 'confirm' => 'one@mail.example.com']]);

        // placed by the child's own key: not by itself, by the parent's member
        self::assertSame(LitigationHold::LEVEL_TENANT, $place($childKey)->holdByLevel);
        $refused = $this->assertRefused(fn () => $lift($childKey), 403, 'hold_lift_level');
        self::assertStringContainsString('managing tenant', $refused->detail);
        self::assertNull($lift($parentMember)->holdAt);

        // placed by the parent's key: not by the child, not by the parent, by an operator
        $held = $place($parentKey);
        self::assertSame([LitigationHold::LEVEL_MANAGING, 'managing_tenant'], [$held->holdByLevel, $held->toApi($child->publicId)['litigation_hold']['placed_from']]);
        $this->assertRefused(fn () => $lift($childKey), 403, 'hold_lift_level');
        $this->assertRefused(fn () => $lift($parentMember), 403, 'hold_lift_level');
        self::assertNull($lift($op)->holdAt);
        $audit = $this->db->row("SELECT detail FROM audit_events WHERE tenant_id = ? AND action = 'mailbox.hold_removed' ORDER BY id DESC LIMIT 1", [$child->id]);
        self::assertSame('managing_tenant', json_decode((string) $audit['detail'], true)['placed_from']);

        // the whole child, held by the parent: only an operator lifts it; the parent's own hold leaves the child free
        $tenants = $this->services->tenantService();
        $tenants->updateChild($parentMember, $parent->publicId, $child->publicId, $tenants->getChild($op, $parent->publicId, $child->publicId)->version, ['litigation_hold' => ['on' => true, 'reason' => 'Matter 8']]);
        $this->assertRefused(fn () => $tenants->updateChild($parentKey, $parent->publicId, $child->publicId, $tenants->getChild($op, $parent->publicId, $child->publicId)->version, ['litigation_hold' => ['on' => false, 'confirm' => 'Customer One']]), 403, 'hold_lift_level');
        self::assertFalse($tenants->updateChild($op, $parent->publicId, $child->publicId, $tenants->getChild($op, $parent->publicId, $child->publicId)->version, ['litigation_hold' => ['on' => false, 'confirm' => 'Customer One']])->onHold());
        $tenants->update($op, $parent->publicId, $tenants->get($op, $parent->publicId)->version, ['litigation_hold' => ['on' => true, 'reason' => 'Matter 9']]);
        self::assertFalse($tenants->getChild($op, $parent->publicId, $child->publicId)->onHold());
        self::assertFalse($this->services->mailDirectory()->retention((string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$child->id]))['hold'] ?? true);
    }

    /** The MCP tools take the hold where their resources do, from the contract. */
    public function testTheToolsTakeTheHold(): void
    {
        $tenant = $this->tenant('Tools Co');
        $keyActor = $this->key($tenant, Scope::ALL, 'MCP key')['actor'];
        $tools = array_column(json_decode(json_encode($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/list', 'params' => []], $keyActor), JSON_THROW_ON_ERROR), true)['result']['tools'], null, 'name');
        foreach (['mailboxes_update', 'shared_mailboxes_update', 'child_tenants_update'] as $tool) {
            self::assertSame(['on', 'reason', 'confirm'], array_keys($tools[$tool]['inputSchema']['properties']['litigation_hold']['properties'] ?? []), $tool);
        }
    }
}
