<?php

declare(strict_types=1);

namespace Mailkern\Tests\Isolation;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeSns;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FeedbackFixtures;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * Work item #291 across tenants: soft bounces of the same address in two tenants never add up, a suppression
 * by the rule lands in the tenant whose mail bounced only, a child without a rule of its own keeps its parent's
 * (and only its own parent's), and only operators and the parent may change a tenant's rule.
 */
final class SoftBounceIsolationTest extends AppTestCase
{
    use SendingFixtures;
    use FeedbackFixtures;

    /** @var array<int, array{connection_id: int, from: string, owner: Actor}> by tenant id */
    private array $senders = [];

    public function testSoftBouncesNeverAddUpAcrossTenantsAndAParentsRuleReachesOnlyItsChildren(): void
    {
        $operator = $this->operatorActor();
        $mine = $this->tenant('mailkern-mine');
        $theirs = $this->tenant('mailkern-theirs');
        $parent = $this->tenant('mailkern-parent');
        $child = $this->services->tenantService()->createChild($operator, $parent->publicId, ['name' => 'mailkern-child']);
        $other = $this->services->tenantService()->createChild($operator, $theirs->publicId, ['name' => 'mailkern-other-child']);
        // The parent's strict rule: two days within five.
        $this->services->tenantService()->update($operator, $parent->publicId, 1, ['soft_bounces' => ['bounce_days' => 2, 'within_days' => 5]]);
        foreach ([$mine, $theirs, $parent, $child, $other] as $i => $tenant) {
            $this->ready($tenant, "mailkern-$i-published.example");
        }
        $this->useFakeSns();
        $address = 'mailkern-shared@example.org';

        // Two days in one tenant, one day in another: three days, but never three in one tenant.
        $this->softBounce($mine, $address, '2026-11-28T09:00:00.000Z');
        $this->softBounce($mine, $address, '2026-11-29T09:00:00.000Z');
        $this->softBounce($theirs, $address, '2026-11-30T09:00:00.000Z');
        self::assertSame([], $this->suppressed($mine, $address));
        self::assertSame([], $this->suppressed($theirs, $address));

        // The third day in the first tenant suppresses there, and nowhere else.
        $this->softBounce($mine, $address, '2026-12-01T09:00:00.000Z');
        self::assertSame(['soft_bounced'], $this->suppressed($mine, $address));
        self::assertSame([$mine->id], array_map('intval', $this->db->column('SELECT tenant_id FROM suppressions')));
        self::assertSame([$mine->id], array_map('intval', $this->db->column("SELECT tenant_id FROM audit_events WHERE action = 'suppression.created'")));

        // The child keeps its parent's rule: two days are enough there; the parent's own count is its own.
        $this->softBounce($child, $address, '2026-11-30T09:00:00.000Z');
        self::assertSame([], $this->suppressed($child, $address));
        $this->softBounce($parent, $address, '2026-12-01T09:00:00.000Z');
        self::assertSame([], $this->suppressed($child, $address), 'the parent\'s bounce is not the child\'s');
        self::assertSame([], $this->suppressed($parent, $address));
        $this->softBounce($child, $address, '2026-12-01T10:00:00.000Z');
        self::assertSame(['soft_bounced'], $this->suppressed($child, $address));
        self::assertSame([], $this->suppressed($parent, $address), 'the child\'s suppression is not the parent\'s');

        // Another parent's child keeps the default (3 days), not this parent's rule.
        $this->softBounce($other, $address, '2026-11-30T09:00:00.000Z');
        $this->softBounce($other, $address, '2026-12-01T09:00:00.000Z');
        self::assertSame([], $this->suppressed($other, $address));
        self::assertSame(['bounce_days' => 3, 'within_days' => 14], $this->services->tenantService()->get($operator, $other->publicId)->effectiveSoftBounces());
    }

    public function testOnlyOperatorsAndTheParentChangeARule(): void
    {
        $parent = $this->tenant('mailkern-parent');
        $child = $this->services->tenantService()->createChild($this->operatorActor(), $parent->publicId, ['name' => 'mailkern-child']);
        $body = ['soft_bounces' => ['bounce_days' => 30, 'within_days' => 30]];

        $parentKey = $this->key($parent, [Scope::TENANTS_READ, Scope::TENANTS_WRITE], 'mailkern-parent-key')['secret'];
        $set = $this->http('PATCH', "/v1/tenants/{$parent->publicId}/children/{$child->publicId}", $parentKey, $body, ['If-Match' => '"v1"']);
        self::assertSame(200, $set->status, $set->body);
        self::assertSame(['bounce_days' => 30, 'within_days' => 30], $set->data()['soft_bounces_effective']);
        self::assertSame(403, $this->http('PATCH', "/v1/tenants/{$parent->publicId}", $parentKey, $body, ['If-Match' => '"v1"'])->status, 'not its own');

        // The child's own key: no change of its rule, and it reads the numbers without their source.
        $childKey = $this->key($child, Scope::ALL, 'mailkern-child-key')['secret'];
        self::assertSame(403, $this->http('PATCH', "/v1/tenants/{$child->publicId}", $childKey, ['soft_bounces' => ['bounce_days' => 2, 'within_days' => 2]], ['If-Match' => '"v2"'])->status);
        $me = $this->http('GET', '/v1/me', $childKey)->data()['tenant'];
        self::assertSame(['bounce_days' => 30, 'within_days' => 30], $me['soft_bounces_effective']);
        self::assertNull($me['parent_tenant_id']);
    }

    private function ready(Tenant $tenant, string $domain): void
    {
        $setup = $this->readyToSend($tenant, $domain);
        $this->senders[$tenant->id] = ['connection_id' => $setup['connection_id'], 'from' => $setup['from'], 'owner' => $this->actorFor($this->member($tenant, 'owner', "owner@$domain"))];
    }

    private function softBounce(Tenant $tenant, string $to, string $at): void
    {
        $s = $this->senders[$tenant->id];
        $sent = $this->sendOne($s['owner'], $tenant, $to, $s['from']);
        $result = $this->feedback($s['connection_id'], FakeSns::sesEvent('Bounce', $sent['ses_id'], $sent['id'], $to, ['bounce' => [
            'bounceType' => 'Transient', 'bounceSubType' => 'MailboxFull', 'timestamp' => $at, 'feedbackId' => 'mailkern-test-soft-' . $sent['ses_id'],
            'bouncedRecipients' => [['emailAddress' => $to, 'action' => 'delayed', 'status' => '4.2.2', 'diagnosticCode' => 'smtp; 452 4.2.2 mailbox full']],
        ]]));
        self::assertSame('processed', $result['outcome'], json_encode($result));
    }

    /** @return list<string> */
    private function suppressed(Tenant $tenant, string $address): array
    {
        return $this->services->suppressionList()->activeReasons($tenant->id, (string) $this->services->suppressionList()->hashOf($address));
    }
}
