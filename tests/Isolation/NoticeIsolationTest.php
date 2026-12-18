<?php

declare(strict_types=1);

namespace Mailkern\Tests\Isolation;

use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;

/**
 * Notices across tenants and roles (#304): a tenant's notices are its own (another tenant's are 404, by id and
 * in lists), only owners (and keys with the notices scopes) read and dismiss them, and a parent's owners reach
 * their children's notices, never the other way round.
 */
final class NoticeIsolationTest extends AppTestCase
{
    public function testANoticeIsTheTenantsOwn(): void
    {
        $mine = $this->tenant('mailkern-mine');
        $theirs = $this->tenant('mailkern-theirs');
        $myNotice = $this->notice($mine, 'Mine');
        $theirNotice = $this->notice($theirs, 'Theirs');
        $secret = $this->key($mine, [Scope::NOTICES_READ, Scope::NOTICES_WRITE], 'mailkern-mine-key')['secret'];

        $list = $this->http('GET', "/v1/tenants/{$mine->publicId}/notices", $secret);
        self::assertSame(200, $list->status, $list->body);
        self::assertSame([$myNotice], array_column($list->data()['data'], 'id'));
        self::assertSame(404, $this->http('GET', "/v1/tenants/{$theirs->publicId}/notices", $secret)->status);
        self::assertSame(404, $this->http('GET', "/v1/tenants/{$mine->publicId}/notices/$theirNotice", $secret)->status, 'another tenant\'s notice under my tenant');
        self::assertSame(404, $this->http('POST', "/v1/tenants/{$mine->publicId}/notices/$theirNotice/dismiss", $secret)->status);
        self::assertSame(404, $this->http('POST', "/v1/tenants/{$theirs->publicId}/notices/$theirNotice/dismiss", $secret)->status);
        self::assertSame('open', $this->db->value('SELECT state FROM notices WHERE public_id = ?', [$theirNotice]));
    }

    public function testOnlyOwnersAndKeysWithTheScopesReadAndDismiss(): void
    {
        $tenant = $this->tenant('mailkern-roles');
        $id = $this->notice($tenant, 'Orders');
        foreach (['member', 'viewer'] as $role) {
            $actor = $this->actorFor($this->member($tenant, $role, "mailkern-$role@example.com"));
            foreach (['list' => fn () => $this->services->noticeService()->list($actor, $tenant->publicId, \Mailkern\Db\ListQuery::fromArray([]), null), 'dismiss' => fn () => $this->services->noticeService()->dismiss($actor, $tenant->publicId, $id)] as $what => $call) {
                try {
                    $call();
                    self::fail("a $role may $what notices");
                } catch (\Mailkern\Kernel\Failure $f) {
                    self::assertSame(403, $f->status, "$role $what");
                }
            }
        }
        $readOnly = $this->key($tenant, [Scope::NOTICES_READ], 'mailkern-read-key')['secret'];
        self::assertSame(200, $this->http('GET', "/v1/tenants/{$tenant->publicId}/notices/$id", $readOnly)->status);
        self::assertSame(403, $this->http('POST', "/v1/tenants/{$tenant->publicId}/notices/$id/dismiss", $readOnly)->status);
        $noScope = $this->key($tenant, [Scope::WEBHOOKS_READ], 'mailkern-webhooks-key')['secret'];
        self::assertSame(403, $this->http('GET', "/v1/tenants/{$tenant->publicId}/notices", $noScope)->status);
        self::assertSame('open', $this->db->value('SELECT state FROM notices'));
    }

    public function testAParentsOwnersReachTheirChildrensNoticesAndNotTheOtherWayRound(): void
    {
        $parent = $this->tenant('mailkern-parent');
        $child = $this->services->tenantService()->createChild($this->operatorActor(), $parent->publicId, ['name' => 'mailkern-child']);
        $childNotice = $this->notice($child, 'Child');
        $parentNotice = $this->notice($parent, 'Parent');

        $parentKey = $this->key($parent, Scope::ALL, 'mailkern-parent-key')['secret'];
        self::assertSame([$childNotice], array_column($this->http('GET', "/v1/tenants/{$child->publicId}/notices", $parentKey)->data()['data'], 'id'));
        self::assertSame(200, $this->http('POST', "/v1/tenants/{$child->publicId}/notices/$childNotice/dismiss", $parentKey)->status);
        self::assertSame([$parentNotice], array_column($this->http('GET', "/v1/tenants/{$parent->publicId}/notices", $parentKey)->data()['data'], 'id'), 'the parent\'s list is its own');

        $childKey = $this->key($child, Scope::ALL, 'mailkern-child-key')['secret'];
        self::assertSame(404, $this->http('GET', "/v1/tenants/{$parent->publicId}/notices", $childKey)->status);
        self::assertSame(404, $this->http('GET', "/v1/tenants/{$parent->publicId}/notices/$parentNotice", $childKey)->status);
    }

    /** An endpoint of the tenant, disabled by Mailkern: its notice's public id. */
    private function notice(Tenant $tenant, string $description): string
    {
        $owner = $this->actorFor($this->member($tenant, 'owner', 'mailkern-owner-' . $tenant->id . '@example.com'));
        $endpoint = $this->services->webhookService()->create($owner, $tenant->publicId, ['url' => 'http://127.0.0.1:9/mailkern?token=mailkern-secret-token', 'description' => $description, 'event_types' => ['*']])['endpoint'];
        return $this->services->noticeService()->endpointDisabled($endpoint, 'Disabled after 50 consecutive failed deliveries.')->publicId;
    }
}
