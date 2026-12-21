<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\MailServer\MailStorageCheck;
use Mailkern\MailServer\TenantStorage;
use Mailkern\Notices\Notice;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;

/**
 * The tenant's mail storage against its cap (#1550, slice S4): `storage` in the usage report from mk-mail's tenant
 * counter (tenants/usage), the 15-minute mail_storage.check with its notices at 90 % and 100 %, once per crossing and
 * ended below 85 %, and the owners' banner (the open notice on every tenant page).
 */
final class TenantStorageReportTest extends AppTestCase
{
    private FakeMailboxData $mail;
    /** @var array{bytes: int, messages: int, counted: bool} what the fake mk-mail answers */
    private array $held = ['bytes' => 0, 'messages' => 0, 'counted' => true];

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeMailboxData();
        $this->mail->usageResponder = fn (array $body): array => isset($body['mailbox_store_ids'])
            ? ['status' => 503, 'body' => ['error' => 'store_unavailable']]
            : ['status' => 200, 'body' => $this->held];
        $this->services->useMailboxData($this->mail);
    }

    private function capped(?int $bytes = 100 << 30, ?int $messages = null): Tenant
    {
        $tenant = $this->tenant('Acme');
        $this->services->mailDirectory()->addDomain($tenant, 'mail.example.com', Actor::system());
        return $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, $tenant->version, ['limits' => ['mail_storage_bytes' => $bytes, 'mail_storage_messages' => $messages]]);
    }

    /** @return array<string, mixed> */
    private function report(Tenant $tenant): array
    {
        $r = $this->http('GET', '/v1/usage', $this->key($tenant, [Scope::USAGE_READ])['secret'], null, [], ['tenant' => $tenant->publicId]);
        self::assertSame(200, $r->status, $r->body);
        $this->assertMatchesResponseSchema('usage.list', 200, $r->data());
        return $r->data();
    }

    public function testTheReportShowsTheStorageAgainstTheCap(): void
    {
        $tenant = $this->capped();
        foreach ([89 => 89, 90 => 90, 100 => 100, 120 => 100] as $used => $percent) {
            $this->held = ['bytes' => $used << 30, 'messages' => 7, 'counted' => true];
            self::assertSame(['bytes' => $used << 30, 'messages' => 7, 'cap_bytes' => 100 << 30, 'cap_messages' => null, 'percent' => $percent, 'counted' => true], $this->report($tenant)['storage'], "$used GiB of 100");
        }
        $last = $this->mail->usageCalls[count($this->mail->usageCalls) - 1];
        self::assertSame([TenantStorage::CALL, ['tenant_store_id' => (string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenant->id])]], $last);

        // the fuller of the two: the messages
        $both = $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, $tenant->version, ['limits' => ['mail_storage_messages' => 10]]);
        $this->held = ['bytes' => 1 << 30, 'messages' => 9, 'counted' => false];
        $storage = $this->report($both)['storage'];
        self::assertSame([90, false], [$storage['percent'], $storage['counted']]);

        // no cap: the figures, without a per cent
        $open = $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, $both->version, ['limits' => ['mail_storage_bytes' => null, 'mail_storage_messages' => null]]);
        self::assertNull($this->report($open)['storage']['percent']);

        // the mail server does not answer, or answers what does not read: not known
        $this->mail->fail = true;
        self::assertNull($this->report($open)['storage']);
        $this->mail->fail = false;
        $this->mail->answer(TenantStorage::CALL, 200, ['bytes' => -1, 'messages' => 0, 'counted' => true]);
        self::assertNull($this->report($open)['storage']);
    }

    public function testTheReportForEveryTenantHasNoStorage(): void
    {
        $this->capped();
        $r = $this->call($this->operatorActor(), 'usage.list');
        self::assertSame(200, $r->status);
        self::assertNull($r->body['storage']);
    }

    public function testANoticeOpensOncePerCrossingAndEndsBelow85(): void
    {
        $tenant = $this->capped();
        $check = $this->services->mailStorageCheck();
        $open = fn (): array => array_map('strval', $this->db->column("SELECT kind FROM notices WHERE tenant_id = ? AND state = 'open' ORDER BY id", [$tenant->id]));

        $this->held['bytes'] = 89 << 30;
        $check->run();
        self::assertSame([], $open());

        $this->held['bytes'] = 90 << 30;
        self::assertSame(1, $check->run()['opened']);
        self::assertSame([Notice::STORAGE_HIGH], $open());
        self::assertSame('Mail storage is 90 % full (90 of 100 GiB). At the cap new mail waits until room is made. Delete mail, or ask for a larger cap.', $this->db->value('SELECT body FROM notices'));
        self::assertSame(0, $check->run()['opened'], 'not again on the next check');
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM jobs WHERE type = 'notice.email'"), 'the owners are told by e-mail once');

        // full takes the place of high
        $this->held['bytes'] = 120 << 30;
        self::assertSame(1, $check->run()['opened']);
        self::assertSame([Notice::STORAGE_FULL], $open());
        $this->held['bytes'] = 95 << 30;
        self::assertSame(0, $check->run()['opened'], 'no high notice while the full crossing lasts');

        // a person dismisses it: not opened again while the crossing lasts
        $id = (string) $this->db->value("SELECT public_id FROM notices WHERE kind = 'mail_storage_full'");
        $owner = $this->member($tenant, 'owner');
        $this->services->noticeService()->dismiss($this->actorFor($owner), $tenant->publicId, $id);
        $this->held['bytes'] = 100 << 30;
        self::assertSame(0, $check->run()['opened']);
        self::assertSame([], $open());

        // 86 % does not end it; below 85 % does, and the next crossing opens a new one
        $this->held['bytes'] = 86 << 30;
        self::assertSame(0, $check->run()['ended']);
        $this->held['bytes'] = 84 << 30;
        self::assertSame(1, $check->run()['ended']);
        self::assertSame(['notice.crossing_ended'], array_map('strval', $this->db->column("SELECT action FROM audit_events WHERE action = 'notice.crossing_ended' AND target_public_id = ?", [$id])));
        self::assertSame(0, $check->run()['ended'], 'ended once');
        $this->held['bytes'] = 101 << 30;
        self::assertSame(1, $check->run()['opened']);
        self::assertSame([Notice::STORAGE_FULL], $open());

        // an open one is resolved below 85 %
        $this->held['bytes'] = 10 << 30;
        $check->run();
        self::assertSame([], $open());
        self::assertSame('resolved', $this->db->value('SELECT state FROM notices ORDER BY id DESC LIMIT 1'));
    }

    public function testNothingChangesOnAFigureThatIsNotKnown(): void
    {
        $tenant = $this->capped();
        $check = $this->services->mailStorageCheck();
        $this->held = ['bytes' => 100 << 30, 'messages' => 1, 'counted' => false];
        self::assertSame(['checked' => 1, 'opened' => 0, 'ended' => 0, 'unknown' => 1], $check->run(), 'not counted yet after a start');
        $this->held['counted'] = true;
        $check->run();
        $this->mail->fail = true;
        self::assertSame(['checked' => 1, 'opened' => 0, 'ended' => 0, 'unknown' => 1], $check->run(), 'the mail server is away');
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM notices WHERE tenant_id = ? AND state = 'open'", [$tenant->id]));

        // the cap removed: the crossing ends without asking the mail server
        $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, $tenant->version, ['limits' => ['mail_storage_bytes' => null]]);
        self::assertSame(1, $check->run()['ended']);
        self::assertSame(['checked' => 0, 'opened' => 0, 'ended' => 0, 'unknown' => 0], $check->run(), 'a tenant without a cap or a crossing is not checked');
    }

    public function testTheWordsNameTheFullerOfTheTwo(): void
    {
        self::assertSame('45 of 50 GiB', MailStorageCheck::usedText(['bytes' => 45 << 30, 'messages' => 1, 'cap_bytes' => 50 << 30, 'cap_messages' => null]));
        self::assertSame('9,000 of 10,000 messages', MailStorageCheck::usedText(['bytes' => 1, 'messages' => 9000, 'cap_bytes' => 50 << 30, 'cap_messages' => 10000]));
        self::assertSame('4.5 of 5 GiB', MailStorageCheck::usedText(['bytes' => (int) (4.5 * (1 << 30)), 'messages' => 1, 'cap_bytes' => 5 << 30, 'cap_messages' => null]));
    }

    public function testOwnersSeeTheBannerAndMembersDoNot(): void
    {
        $tenant = $this->capped();
        $this->held['bytes'] = 100 << 30;
        $this->services->mailStorageCheck()->run();
        $owner = $this->signIn($this->member($tenant, 'owner', 'mailkern-owner@example.com'));
        $page = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/messages"));
        self::assertSame('Mail storage is full', trim((string) $page->query('//*[@data-notice-title]')->item(0)?->textContent));
        self::assertSame("/tenants/{$tenant->publicId}/usage", $page->query('//a[@data-notice-open]/@href')->item(0)?->nodeValue);

        $member = $this->signIn($this->member($tenant, 'member', 'mailkern-member@example.com'));
        self::assertSame(0, $this->dom($this->browser($member, 'GET', "/tenants/{$tenant->publicId}/messages"))->query('//*[@data-notices]')->length);
    }
}
