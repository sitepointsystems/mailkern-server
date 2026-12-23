<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tests\Support\AppTestCase;

/** The operators' page of the domains mail may be forwarded to, and "Forward to" on both mailbox pages (work item #1754). */
final class ForwardDomainPagesTest extends AppTestCase
{
    private const string PAGE = '/platform/forward-domains';
    private const string MAILBOX_PASSWORD = 'mailkern-page-password';

    private static function text(\DOMXPath $x, string $query): string
    {
        return trim((string) preg_replace('/\s+/', ' ', (string) $x->query($query)->item(0)?->textContent));
    }

    public function testAnOperatorAddsAndRemovesADomain(): void
    {
        $operator = $this->operatorSession();
        $page = $this->dom($this->browser($operator, 'GET', self::PAGE));
        self::assertStringContainsString('no mailbox can forward', self::text($page, '//main'));

        $bad = $this->browser($operator, 'POST', self::PAGE, ['domain' => '192.0.2.1']);
        self::assertSame(422, $bad->status);
        self::assertStringContainsString('full domain name', self::text($this->dom($bad), '//form[@data-forward-domain-form]'));
        self::assertSame('192.0.2.1', $this->dom($bad)->query('//input[@name="domain"]/@value')->item(0)?->nodeValue, 'what was typed stays');

        $added = $this->browser($operator, 'POST', self::PAGE, ['domain' => 'in.example.com']);
        self::assertSame([303, self::PAGE], [$added->status, $added->headers['Location'] ?? null], $added->body);
        $twice = $this->browser($operator, 'POST', self::PAGE, ['domain' => 'in.example.com']);
        self::assertSame(409, $twice->status);
        self::assertStringContainsString('on the list already', self::text($this->dom($twice), '//form[@data-forward-domain-form]'));

        $tenant = $this->tenant('Acme');
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        foreach (['one', 'two'] as $name) {
            $this->services->mailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => "$name@mail.example.com", 'password' => self::MAILBOX_PASSWORD, 'forward_to' => "$name@in.example.com"]);
        }
        $id = (string) $this->db->value('SELECT public_id FROM mail_forward_domains');
        $list = $this->browser($operator, 'GET', self::PAGE);
        $this->assertRowMenusOutsideOverflow($list);
        $page = $this->dom($list);
        self::assertSame('2', self::text($page, "//*[@data-row='$id']//*[@data-mailbox-count]"));
        self::assertSame(self::PAGE . "/$id/remove", $page->query("//*[@data-kebab-for='$id']//*[@data-action='remove']/@data-modal-url")->item(0)?->nodeValue);

        // the modal says how many mailboxes forward there, and opening it removes nothing
        $modal = $this->dom($this->browser($operator, 'GET', self::PAGE . "/$id/remove"));
        self::assertStringContainsString('2 mailboxes forward to it', self::text($modal, '//*[@data-mailboxes="2"]'));
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM mail_forward_domains'));
        $removed = $this->browser($operator, 'POST', self::PAGE . "/$id/remove");
        self::assertSame([303, self::PAGE], [$removed->status, $removed->headers['Location'] ?? null], $removed->body);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mail_forward_domains'));
        self::assertStringContainsString('Domain removed', self::text($this->dom($this->browser($operator, 'GET', self::PAGE)), '//*[@data-toast="ok"]'));
        self::assertSame(1, $this->dom($this->browser($operator, 'GET', self::PAGE . "/$id/remove"))->query('//*[@data-modal-error]')->length);
    }

    public function testATenantsOwnerSeesNothingOfTheList(): void
    {
        $id = (string) $this->services->forwardDomainService()->create($this->operatorActor(), ['domain' => 'in.example.com'])['id'];
        $owner = $this->signIn($this->member($this->tenant('Acme'), 'owner', 'owner@example.com'));
        self::assertSame(403, $this->browser($owner, 'GET', self::PAGE)->status);
        self::assertSame(403, $this->browser($owner, 'POST', self::PAGE, ['domain' => 'own.example'])->status);
        self::assertStringNotContainsString('in.example.com', $this->browser($owner, 'GET', self::PAGE . "/$id/remove")->body);
        self::assertSame(403, $this->browser($owner, 'POST', self::PAGE . "/$id/remove")->status);
        self::assertSame(['in.example.com'], $this->db->column('SELECT domain FROM mail_forward_domains'));
        self::assertStringNotContainsString(self::PAGE, $this->browser($owner, 'GET', '/profile')->body);
    }

    public function testForwardToOnBothMailboxPages(): void
    {
        $this->services->forwardDomainService()->create($this->operatorActor(), ['domain' => 'in.example.com']);
        $tenant = $this->tenant('Acme');
        $this->services->mailDomainService()->create($this->operatorActor(), $tenant->publicId, ['domain' => 'mail.example.com']);
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        foreach (['mailboxes' => ['password' => self::MAILBOX_PASSWORD, 'protocols' => ['imap'], 'state' => 'active'], 'shared-mailboxes' => []] as $kind => $more) {
            $base = "/tenants/{$tenant->publicId}/$kind";
            $address = str_replace('-', '', $kind) . '@mail.example.com';
            $stored = fn (): mixed => $this->db->value('SELECT forward_to FROM mailboxes WHERE address = ?', [$address]);
            self::assertSame(1, $this->dom($this->browser($owner, 'GET', "$base/new"))->query('//input[@name="forward_to"]')->length, $kind);

            // left empty: none
            $created = $this->browser($owner, 'POST', $base, ['address' => $address, 'forward_to' => ''] + $more);
            self::assertSame(303, $created->status, $created->body);
            self::assertNull($stored());

            $id = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', [$address]);
            $edit = function (string $forward) use ($owner, $base, $id, $more): \Mailkern\Http\Response {
                $version = (string) $this->db->value('SELECT version FROM mailboxes WHERE public_id = ?', [$id]);
                return $this->browser($owner, 'POST', "$base/$id", ['forward_to' => $forward, '_version' => $version] + array_diff_key($more, ['password' => 1]));
            };
            $refused = $edit('a@other.example');
            self::assertSame(422, $refused->status, $kind);
            self::assertStringContainsString('not on the list of domains', $refused->body);
            self::assertNull($stored());
            $saved = $edit('a@in.example.com');
            self::assertSame(303, $saved->status, $saved->body);
            self::assertSame('a@in.example.com', $stored());
            self::assertSame('a@in.example.com', $this->dom($this->browser($owner, 'GET', "$base/$id/edit"))->query('//input[@name="forward_to"]/@value')->item(0)?->nodeValue, $kind);
            if ($kind === 'mailboxes') { // a shared mailbox has its form only, no page of its own
                self::assertStringContainsString('a@in.example.com', self::text($this->dom($this->browser($owner, 'GET', "$base/$id")), '//*[@data-forward-to]'));
            }
            self::assertSame(303, $edit('')->status);
            self::assertNull($stored());
        }
    }
}
