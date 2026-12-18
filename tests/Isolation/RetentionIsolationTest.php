<?php

declare(strict_types=1);

namespace Mailkern\Tests\Isolation;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * Retention (slice 13) per tenant: a purge under one tenant's setting never touches another tenant's mail; a
 * child tenant without a setting of its own keeps its parent's, one with its own keeps that, and a parent's
 * setting reaches its own children only. Who may change a setting follows the tenant rules: operators on any
 * tenant, a parent's key or owner on its children, and nobody on a tenant through a child.
 */
final class RetentionIsolationTest extends AppTestCase
{
    use SendingFixtures;

    private int $sent = 0;

    public function testAPurgeFollowsEachTenantsOwnSettingAndAParentsReachesOnlyItsChildren(): void
    {
        $short = $this->tenant('Short Co');
        $long = $this->tenant('Long Co');
        $parent = $this->tenant('Parent Co');
        $operator = $this->operatorActor();
        $inherits = $this->services->tenantService()->createChild($operator, $parent->publicId, ['name' => 'Inherits']);
        $own = $this->services->tenantService()->createChild($operator, $parent->publicId, ['name' => 'Own setting', 'retention' => ['message_bodies_days' => 30, 'ledger_days' => 60]]);
        $otherParent = $this->tenant('Other parent');
        $otherChild = $this->services->tenantService()->createChild($operator, $otherParent->publicId, ['name' => 'Other child']);
        $this->retention($short, ['ledger_days' => 1, 'message_bodies_days' => 1]);
        $this->retention($parent, ['ledger_days' => 1, 'message_bodies_days' => 1]);

        $messages = [];
        foreach ([$short, $long, $parent, $inherits, $own, $otherParent, $otherChild] as $i => $tenant) {
            $messages[$tenant->name] = $this->sendIn($tenant, "mailkern-$i-published.example");
        }
        $this->db->execute("UPDATE outbox_events SET state = 'dispatched' WHERE state = 'pending'");
        self::assertSame(['message_bodies_days' => 1, 'ledger_days' => 1, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $this->tenantNow($inherits)->effectiveRetention(), 'a child keeps its parent\'s setting');
        self::assertSame(['message_bodies_days' => 30, 'ledger_days' => 60, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $this->tenantNow($own)->effectiveRetention());
        self::assertSame(['message_bodies_days' => 3, 'ledger_days' => 30, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $this->tenantNow($otherChild)->effectiveRetention(), 'another parent\'s setting never applies');

        $this->clock->advance('P2D');
        $this->services->retentionPurge()->run();

        $left = fn (string $name): bool => $this->db->row('SELECT id FROM messages WHERE public_id = ?', [$messages[$name]]) !== null;
        self::assertFalse($left('Short Co'));
        self::assertTrue($left('Long Co'), 'another tenant\'s mail stays');
        self::assertFalse($left('Parent Co'));
        self::assertFalse($left('Inherits'), 'the parent\'s setting covers a child without its own');
        self::assertTrue($left('Own setting'), 'a child with its own setting keeps it');
        self::assertTrue($left('Other parent'));
        self::assertTrue($left('Other child'));

        // Each purge is recorded in the trail of the tenant it purged, and nowhere else.
        $trails = array_map('intval', $this->db->column("SELECT tenant_id FROM audit_events WHERE action = 'tenant.retention_purged' ORDER BY tenant_id"));
        $expected = [$short->id, $parent->id, $inherits->id];
        sort($expected);
        self::assertSame($expected, $trails);
        // The child's own trail and its tenant answer name no parent.
        $detail = (string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'tenant.retention_purged' AND tenant_id = ?", [$inherits->id]);
        self::assertStringNotContainsString('Parent Co', $detail);
        self::assertStringNotContainsString($parent->publicId, $detail);
    }

    public function testWhoMayChangeARetentionSetting(): void
    {
        $parent = $this->tenant('Parent Co');
        $other = $this->tenant('Other Co');
        $child = $this->services->tenantService()->createChild($this->operatorActor(), $parent->publicId, ['name' => 'Child']);
        $body = ['retention' => ['message_bodies_days' => 5, 'ledger_days' => 10]];

        // A parent's key with tenants:write sets its child's retention through the children path.
        $parentKey = $this->key($parent, [Scope::TENANTS_READ, Scope::TENANTS_WRITE], 'Parent key');
        $set = $this->http('PATCH', "/v1/tenants/{$parent->publicId}/children/{$child->publicId}", $parentKey['secret'], $body, ['If-Match' => '"v1"']);
        self::assertSame(200, $set->status, $set->body);
        self::assertSame(['message_bodies_days' => 5, 'ledger_days' => 10, 'audit_days' => null, 'usage_days' => null, 'trace_days' => null, 'quarantine_days' => null, 'mail_trash_days' => null, 'mail_junk_days' => null, 'mail_days' => null], $set->data()['retention']);
        // ... but not another tenant's, nor its own through tenants.update (operators only).
        self::assertSame(404, $this->http('PATCH', "/v1/tenants/{$parent->publicId}/children/{$other->publicId}", $parentKey['secret'], $body, ['If-Match' => '"v1"'])->status);
        self::assertSame(403, $this->http('PATCH', "/v1/tenants/{$parent->publicId}", $parentKey['secret'], $body, ['If-Match' => '"v1"'])->status);

        // A child's own key cannot change its retention or reach its parent's.
        $childKey = $this->key($child, Scope::ALL, 'Child key');
        self::assertSame(403, $this->http('PATCH', "/v1/tenants/{$child->publicId}", $childKey['secret'], $body, ['If-Match' => '"v2"'])->status);
        self::assertSame(404, $this->http('PATCH', "/v1/tenants/{$parent->publicId}/children/{$child->publicId}", $childKey['secret'], $body, ['If-Match' => '"v2"'])->status);
        // What the child is told about itself: the numbers that apply, never where they came from.
        $me = $this->http('GET', '/v1/me', $childKey['secret'])->data()['tenant'];
        self::assertSame(['message_bodies_days' => 5, 'ledger_days' => 10, 'audit_days' => 30, 'usage_days' => 30, 'trace_days' => 30, 'quarantine_days' => 30, 'mail_trash_days' => 30, 'mail_junk_days' => 30, 'mail_days' => 0], $me['retention_effective']);
        self::assertNull($me['parent_tenant_id']);

        // A member of the parent without tenants:write cannot.
        $viewer = $this->signIn($this->member($parent, 'viewer', 'viewer@example.com'));
        self::assertSame(403, $this->httpAs($viewer, 'PATCH', "/v1/tenants/{$parent->publicId}/children/{$child->publicId}", $body, ['If-Match' => '"v2"'])->status);
    }

    private function sendIn(Tenant $tenant, string $domain): string
    {
        $this->readyToSend($tenant, $domain);
        $owner = $this->actorFor($this->member($tenant, 'owner', "owner@$domain"));
        $this->tick();
        $id = $this->services->messageService()->send($owner, $tenant->publicId, ['from' => "news@$domain", 'to' => ["reader@$domain"], 'subject' => 'Hello', 'text' => 'Hi'])['messages'][0]->publicId;
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(++$this->sent));
        $this->runDelivery();
        return $id;
    }

    /** @param array<string, ?int> $retention */
    private function retention(Tenant $tenant, array $retention): void
    {
        $this->services->tenantService()->update(Actor::system(), $tenant->publicId, $this->tenantNow($tenant)->version, ['retention' => $retention]);
    }

    private function tenantNow(Tenant $tenant): Tenant
    {
        return $this->services->tenantRepository()->byId($tenant->id) ?? throw new \LogicException('no tenant');
    }
}
