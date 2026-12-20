<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\MailServer\MailboxUsage;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;

/**
 * Work item #945: what a mailbox holds, in mailboxes.list and .get and on the tenant dashboard. mk-mail answers it
 * (mailserver/internal/usage) in one call per list; without an answer the use is null and nothing else changes.
 */
final class MailboxUsageApiTest extends AppTestCase
{
    private FakeMailboxData $mail;

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeMailboxData();
        $this->services->useMailboxData($this->mail);
    }

    /** @return array{0: Tenant, 1: array<string, string>} the tenant and its mailboxes' store ids by address */
    private function seed(): array
    {
        $tenant = $this->tenant('Acme');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'mail.example.com', Actor::system());
        $directory->addMailbox($tenant, 'full@mail.example.com', 'mailkern-mailbox-password', Actor::system(), 1_000_000, null, ['imap']);
        $directory->addMailbox($tenant, 'count@mail.example.com', 'mailkern-mailbox-password', Actor::system(), 1_000_000, 100, ['imap']);
        $directory->addMailbox($tenant, 'open@mail.example.com', 'mailkern-mailbox-password', Actor::system(), null, null, ['imap']);
        $stores = array_column($this->db->rows('SELECT address, store_id FROM mailboxes WHERE tenant_id = ?', [$tenant->id]), 'store_id', 'address');
        return [$tenant, array_map('strval', $stores)];
    }

    /** @param array<string, string> $stores */
    private function answerUsage(array $stores): void
    {
        $this->mail->answer(MailboxUsage::CALL, 200, ['usage' => [
            $stores['full@mail.example.com'] => ['bytes' => 950_000, 'messages' => 12],
            $stores['count@mail.example.com'] => ['bytes' => 10_000, 'messages' => 100],
            $stores['open@mail.example.com'] => ['bytes' => 5, 'messages' => 1],
        ]]);
    }

    public function testTheListCarriesWhatEachMailboxHoldsFromOneCall(): void
    {
        [$tenant, $stores] = $this->seed();
        $this->answerUsage($stores);
        $list = $this->http('GET', "/v1/tenants/{$tenant->publicId}/mailboxes", $this->key($tenant, [Scope::MAILBOXES_READ])['secret']);
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatchesResponseSchema('mailboxes.list', 200, $list->data());
        $usage = array_column($list->data()['data'], 'usage', 'address');
        self::assertSame(['bytes' => 950_000, 'messages' => 12, 'percent' => 95], $usage['full@mail.example.com'], 'bytes against the byte quota');
        self::assertSame(['bytes' => 10_000, 'messages' => 100, 'percent' => 100], $usage['count@mail.example.com'], 'the fuller of the two: the messages');
        self::assertSame(['bytes' => 5, 'messages' => 1, 'percent' => null], $usage['open@mail.example.com'], 'no quota: no per cent');

        self::assertCount(1, $this->mail->usageCalls, 'one call for the whole page');
        [$call, $body] = $this->mail->usageCalls[0];
        self::assertSame(MailboxUsage::CALL, $call);
        self::assertSame((string) $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenant->id]), $body['tenant_store_id']);
        $asked = $body['mailbox_store_ids'];
        sort($asked);
        $want = array_values($stores);
        sort($want);
        self::assertSame($want, $asked, 'this tenant\'s mailboxes, by store id');
    }

    public function testOneMailboxAndWhatIsNotKnown(): void
    {
        [$tenant, $stores] = $this->seed();
        $key = $this->key($tenant, [Scope::MAILBOXES_READ])['secret'];
        $id = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['full@mail.example.com']);
        $path = "/v1/tenants/{$tenant->publicId}/mailboxes/$id";

        $this->mail->answer(MailboxUsage::CALL, 200, ['usage' => [$stores['full@mail.example.com'] => ['bytes' => 1_200_000, 'messages' => 3]]]);
        $got = $this->http('GET', $path, $key);
        $this->assertMatchesResponseSchema('mailboxes.get', 200, $got->data());
        self::assertSame(['bytes' => 1_200_000, 'messages' => 3, 'percent' => 100], $got->data()['usage'], 'over the quota is 100');
        self::assertSame([$stores['full@mail.example.com']], $this->mail->usageCalls[0][1]['mailbox_store_ids']);

        // left out of the answer, an answer that does not read, an error, the mail server away: not known, still 200
        foreach ([
            ['status' => 200, 'body' => ['usage' => []]],
            ['status' => 200, 'body' => ['usage' => [$stores['full@mail.example.com'] => ['bytes' => -1, 'messages' => 3]]]],
            ['status' => 200, 'body' => ['usage' => [$stores['full@mail.example.com'] => ['bytes' => '12', 'messages' => 3]]]],
            ['status' => 503, 'body' => ['error' => 'store_unavailable']],
        ] as $n => $answer) {
            $this->mail->answer(MailboxUsage::CALL, $answer['status'], $answer['body']);
            $r = $this->http('GET', $path, $key);
            self::assertSame([200, null], [$r->status, $r->data()['usage']], "case $n");
        }
        $this->mail->fail = true;
        $away = $this->http('GET', $path, $key);
        self::assertSame([200, null], [$away->status, $away->data()['usage']]);
        $list = $this->http('GET', "/v1/tenants/{$tenant->publicId}/mailboxes", $key);
        self::assertSame(200, $list->status);
        self::assertSame([null, null, null], array_column($list->data()['data'], 'usage'));
    }

    public function testADeletedMailboxIsNotAskedForAndAnotherTenantsNever(): void
    {
        [$tenant, $stores] = $this->seed();
        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $id = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['open@mail.example.com']);
        $this->services->mailboxService()->delete($owner, $tenant->publicId, $id);
        $this->mail->usageCalls = [];
        $key = $this->key($tenant, [Scope::MAILBOXES_READ])['secret'];
        $gone = $this->http('GET', "/v1/tenants/{$tenant->publicId}/mailboxes/$id", $key);
        self::assertSame([200, null], [$gone->status, $gone->data()['usage']]);
        self::assertSame([], $this->mail->usageCalls, 'a deleted mailbox is not asked for');

        // the usage service takes one tenant's mailboxes only: another's ids find nothing to ask for
        $other = $this->tenant('Other');
        $mine = array_map('intval', $this->db->column('SELECT id FROM mailboxes WHERE tenant_id = ?', [$tenant->id]));
        self::assertSame([], $this->services->mailboxUsage()->of($other->id, $mine));
        self::assertSame([], $this->mail->usageCalls);
        unset($stores);
    }

    public function testTheListPageAndTheDashboardShowIt(): void
    {
        [$tenant, $stores] = $this->seed();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));

        $this->answerUsage($stores);
        $x = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/mailboxes"));
        $cells = array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($x->query('//*[@data-mailbox-usage]/@data-mailbox-usage') ?: []));
        sort($cells, SORT_STRING);
        self::assertSame(['', '100', '95'], $cells);

        // the dashboard reads the list as well: the fullest mailbox with a quota
        $this->mail->usageResponder = function (array $body) use ($stores): array {
            return ['status' => 200, 'body' => ['usage' => [
                $stores['full@mail.example.com'] => ['bytes' => 950_000, 'messages' => 12],
                $stores['count@mail.example.com'] => ['bytes' => 10_000, 'messages' => 10],
                $stores['open@mail.example.com'] => ['bytes' => 99_000_000, 'messages' => 1],
            ]]];
        };
        $d = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}"));
        self::assertSame(['95'], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($d->query('//*[@data-mailbox-fullest]/@data-mailbox-fullest') ?: [])), 'a mailbox without a quota is never the fullest');
        self::assertStringContainsString('full@mail.example.com', (string) $d->query('//*[@data-mailbox-fullest]')->item(0)?->textContent);

        // the mail server away: no fullest line, the tile as before
        $this->mail->fail = true;
        $away = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}"));
        self::assertSame(0, $away->query('//*[@data-mailbox-fullest]')->length);
        self::assertSame(1, $away->query('//*[@data-tile="mailboxes"]')->length);
    }

    public function testThePercentIsRoundedDown(): void
    {
        self::assertSame(['bytes' => 999, 'messages' => 0, 'percent' => 99], MailboxUsage::toApi(['bytes' => 999, 'messages' => 0], 1000, null));
        self::assertSame(['bytes' => 0, 'messages' => 0, 'percent' => 0], MailboxUsage::toApi(['bytes' => 0, 'messages' => 0], 1000, 10));
        self::assertNull(MailboxUsage::toApi(null, 1000, 10));
    }
}
