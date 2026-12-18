<?php

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Users\User;

/**
 * Notices in the UI (#304): an open notice shows as a banner on every tab of the tenant for its owners (not for
 * members), links to the endpoint, and goes once dismissed, back to the tab it was dismissed from.
 */
final class NoticePagesTest extends AppTestCase
{
    public function testOwnersSeeTheBannerAndDismissIt(): void
    {
        $tenant = $this->tenant('mailkern-acme');
        $ownerRow = $this->member($tenant, 'owner', 'mailkern-owner@example.com');
        $id = $this->notice($tenant, $ownerRow);
        $owner = $this->signIn($ownerRow);
        $endpointId = (string) $this->db->value('SELECT subject_public_id FROM notices');

        $page =$this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/messages"));
        self::assertSame(1, $page->query("//*[@data-notice='$id']")->length);
        self::assertSame('Webhook endpoint "Orders" was disabled', trim((string) $page->query('//*[@data-notice-title]')->item(0)?->textContent));
        self::assertSame("/tenants/{$tenant->publicId}/webhooks/$endpointId", $page->query('//a[@data-notice-open]/@href')->item(0)?->nodeValue);
        self::assertSame("/tenants/{$tenant->publicId}/messages", $page->query("//form[.//*[@data-notice-dismiss]]//input[@name='return']/@value")->item(0)?->nodeValue);
        self::assertSame(1, $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/webhooks"))->query('//*[@data-notices]')->length, 'on every tab');

        $member = $this->signIn($this->member($tenant, 'member', 'mailkern-member@example.com'));
        $seen = $this->browser($member, 'GET', "/tenants/{$tenant->publicId}/messages");
        self::assertSame(200, $seen->status);
        self::assertSame(0, $this->dom($seen)->query('//*[@data-notices]')->length, 'members are not shown notices');

        $done = $this->browser($owner, 'POST', "/tenants/{$tenant->publicId}/notices/$id/dismiss", ['return' => "/tenants/{$tenant->publicId}/messages"]);
        self::assertSame(303, $done->status, $done->body);
        self::assertSame("/tenants/{$tenant->publicId}/messages", $done->headers['Location']);
        self::assertSame('dismissed', $this->db->value('SELECT state FROM notices'));
        self::assertSame(0, $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/messages"))->query('//*[@data-notices]')->length);
    }

    public function testTheReturnAddressStaysInsideTheTenant(): void
    {
        $tenant = $this->tenant('mailkern-acme');
        $ownerRow = $this->member($tenant, 'owner', 'mailkern-owner@example.com');
        $id = $this->notice($tenant, $ownerRow);
        $owner = $this->signIn($ownerRow);
        $done = $this->browser($owner, 'POST', "/tenants/{$tenant->publicId}/notices/$id/dismiss", ['return' => '//evil.example/x']);
        self::assertSame(303, $done->status, $done->body);
        self::assertSame("/tenants/{$tenant->publicId}/webhooks", $done->headers['Location']);
    }

    private function notice(Tenant $tenant, User $ownerRow): string
    {
        $endpoint = $this->services->webhookService()->create($this->actorFor($ownerRow), $tenant->publicId, ['url' => 'http://127.0.0.1:9/mailkern?token=mailkern-secret-token', 'description' => 'Orders', 'event_types' => ['*']])['endpoint'];
        return $this->services->noticeService()->endpointDisabled($endpoint, 'Disabled after 50 consecutive failed deliveries.')->publicId;
    }
}
