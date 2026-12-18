<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Http\Request;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\InternalApi;
use Mailkern\MailServer\Linked\MailServerLinkedAccountRemoval;
use Mailkern\MailServer\Mailbox;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeLinkedAccountCheck;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;

/**
 * Removing a linked account carries out the person's choice for its copied mail (#1033): mk-mail is asked first, with
 * the account's own store ids, and the account goes only once mk-mail has taken the removal on. A refusal leaves the
 * account as it was.
 */
final class LinkedAccountRemovalTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string MAILBOX_PW = 'mailkern-mailbox-password';
    private const string APP_PASSWORD = 'linked-app-password-never-shown-0123';
    private const string ADDRESS = 'person@gmail.example';

    private FakeMailboxData $mailServer;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $check = new FakeLinkedAccountCheck();
        foreach (['imap.gmail.com:993', 'smtp.gmail.com:465'] as $server) {
            $check->logins["$server/" . self::ADDRESS] = self::APP_PASSWORD;
        }
        $this->services->useLinkedAccountCheck($check);
        $this->mailServer = new FakeMailboxData();
        $this->services->useLinkedAccountRemoval(new MailServerLinkedAccountRemoval($this->mailServer));
    }

    /**
     * LinkedAccount/set as mk-mail hands it on for $mailbox.
     *
     * @param array<string, mixed> $args
     * @return array<string, mixed> its response
     */
    private function set(Mailbox $mailbox, array $args): array
    {
        $body = json_encode([
            'mailbox' => ['address' => $mailbox->address, 'store' => ['tenant' => $mailbox->tenantStoreId, 'mailbox' => $mailbox->storeId]],
            'method' => 'LinkedAccount/set',
            'arguments' => $args + ['accountId' => 'm1'],
        ], JSON_THROW_ON_ERROR);
        $headers = ['authorization' => 'Bearer ' . self::TOKEN, 'content-type' => 'application/json'];
        $r = $this->services->httpKernel()->handle(new Request('POST', '/internal/v1/linked-accounts/jmap', 'int-' . bin2hex(random_bytes(4)), $headers, [], $body, [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
        self::assertSame(200, $r->status, $r->body);
        return $r->data()['response'];
    }

    /** @return array{tenant: Tenant, mailbox: Mailbox} */
    private function setUpMailbox(string $name = 'Mail Co', string $domain = 'mail.example.com'): array
    {
        $tenant = $this->tenant($name);
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, $domain, Actor::system());
        return ['tenant' => $tenant, 'mailbox' => $directory->addMailbox($tenant, "one@$domain", self::MAILBOX_PW, Actor::system(), 5_000_000, null, ['imap', 'smtp', 'jmap'])];
    }

    private function link(Mailbox $mailbox): string
    {
        $set = $this->set($mailbox, ['create' => ['new' => ['address' => self::ADDRESS, 'preset' => 'gmail', 'password' => self::APP_PASSWORD]]]);
        return (string) $set['created']['new']['id'];
    }

    private function rows(string $id): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM linked_accounts WHERE public_id = ?', [$id]);
    }

    /** @return list<array<string, mixed>> the audited removals */
    private function removals(): array
    {
        return array_map(
            static fn (mixed $detail): array => json_decode((string) $detail, true, 8, JSON_THROW_ON_ERROR),
            $this->db->column("SELECT detail FROM audit_events WHERE action = 'mailbox.linked_account_removed' ORDER BY id"),
        );
    }

    public function testTheChoiceIsCarriedOutBeforeTheAccountGoes(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        ['mailbox' => $other] = $this->setUpMailbox('Other Co', 'other.example.com');
        $others = $this->link($other);
        foreach ([[true, 'removed'], [false, 'removing']] as [$keep, $state]) {
            $id = $this->link($mailbox);
            $store = (string) $this->db->value('SELECT store_id FROM linked_accounts WHERE public_id = ?', [$id]);
            $this->mailServer->calls = [];
            $this->mailServer->responder = function () use ($id, $state): array {
                self::assertSame(1, $this->rows($id), 'the account is there until mk-mail has taken the removal on');
                return ['status' => 200, 'body' => ['state' => $state]];
            };

            // another mailbox cannot remove it, and mk-mail is not asked
            self::assertSame('notFound', $this->set($other, ['destroy' => [$id], 'onDestroyKeepMail' => $keep])['notDestroyed'][$id]['type']);
            self::assertSame([], $this->mailServer->calls);

            self::assertSame([$id], $this->set($mailbox, ['destroy' => [$id], 'onDestroyKeepMail' => $keep])['destroyed']);
            self::assertSame([[MailServerLinkedAccountRemoval::REMOVE, [
                'id' => $id, 'tenant_store_id' => $mailbox->tenantStoreId, 'mailbox_store_id' => $mailbox->storeId, 'store_id' => $store, 'keep_mail' => $keep,
            ]]], $this->mailServer->calls);
            self::assertSame(0, $this->rows($id));

            // a second remove is notFound, and mk-mail is not asked again
            self::assertSame('notFound', $this->set($mailbox, ['destroy' => [$id], 'onDestroyKeepMail' => $keep])['notDestroyed'][$id]['type']);
            self::assertCount(1, $this->mailServer->calls);
        }
        self::assertSame([true, false], array_column($this->removals(), 'keep_mail'));
        self::assertSame(1, $this->rows($others), 'the other mailbox\'s account is untouched');
    }

    public function testARefusalLeavesTheAccountAsItWas(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $id = $this->link($mailbox);
        $before = $this->db->row('SELECT * FROM linked_accounts WHERE public_id = ?', [$id]);
        $refusals = [
            [507, 'over_quota', 'overQuota'], [409, 'too_many_folders', 'forbidden'], [409, 'folder_full', 'forbidden'],
            [503, 'unavailable', 'serverUnavailable'], [404, 'not_found', 'serverUnavailable'], [409, 'mismatch', 'serverUnavailable'],
        ];
        foreach ($refusals as [$status, $code, $type]) {
            $this->mailServer->answer(MailServerLinkedAccountRemoval::REMOVE, $status, ['code' => $code]);
            self::assertSame($type, $this->set($mailbox, ['destroy' => [$id], 'onDestroyKeepMail' => true])['notDestroyed'][$id]['type'], $code);
        }
        // a 200 that does not say what was done is no removal either
        $this->mailServer->answer(MailServerLinkedAccountRemoval::REMOVE, 200, []);
        self::assertSame('serverUnavailable', $this->set($mailbox, ['destroy' => [$id], 'onDestroyKeepMail' => true])['notDestroyed'][$id]['type']);
        $this->mailServer->fail = true;
        self::assertSame('serverUnavailable', $this->set($mailbox, ['destroy' => [$id], 'onDestroyKeepMail' => false])['notDestroyed'][$id]['type']);
        self::assertSame($before, $this->db->row('SELECT * FROM linked_accounts WHERE public_id = ?', [$id]));
        self::assertSame([], $this->removals());
    }

    public function testTheConsoleKeepsTheMailAndSaysWhyItCannot(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->setUpMailbox();
        $id = $this->link($mailbox);
        $secret = $this->key($tenant, [Scope::LINKED_ACCOUNTS_WRITE], 'Linked key')['secret'];
        $publicId = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE store_id = ?', [$mailbox->storeId]);
        $path = "/v1/tenants/{$tenant->publicId}/mailboxes/$publicId/linked-accounts/$id";
        foreach ([[507, 'over_quota', 409, 'over_quota'], [503, 'unavailable', 503, 'mail_server_unavailable']] as [$status, $code, $expected, $problem]) {
            $this->mailServer->answer(MailServerLinkedAccountRemoval::REMOVE, $status, ['code' => $code]);
            $r = $this->http('DELETE', $path, $secret);
            self::assertSame([$expected, $problem], [$r->status, $r->data()['code'] ?? null]);
            $this->assertMatchesResponseSchema('linked_accounts.delete', $expected, $r->data());
            self::assertSame(1, $this->rows($id));
        }
        $this->mailServer->answer(MailServerLinkedAccountRemoval::REMOVE, 200, ['state' => 'removed']);
        self::assertSame(204, $this->http('DELETE', $path, $secret)->status);
        self::assertTrue($this->mailServer->calls[2][1]['keep_mail']);
        self::assertSame(0, $this->rows($id));
        self::assertSame([true], array_column($this->removals(), 'keep_mail'));
    }

    public function testWithoutAMailServerThereIsNoCopyToRemove(): void
    {
        ['mailbox' => $mailbox] = $this->setUpMailbox();
        $id = $this->link($mailbox);
        $this->services->useLinkedAccountRemoval(null);
        self::assertSame([$id], $this->set($mailbox, ['destroy' => [$id], 'onDestroyKeepMail' => true])['destroyed']);
        self::assertSame([], $this->mailServer->calls);
        self::assertSame(0, $this->rows($id));
    }
}
