<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Ui;

use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;

/**
 * The tenant's default quota and storage cap on screen (#1550, slice S5): the cap on the operators' tenant form and on
 * a parent's child tenant form, the owners' Mail defaults page (tenants.mail_defaults_get and _update), the mailbox
 * create form naming the default and leaving a blank quota to it, and the storage bar on the Usage tab and the
 * dashboard's Mailboxes tile.
 */
final class TenantStorageCapPagesTest extends AppTestCase
{
    /** @var array{bytes: int, messages: int, counted: bool} what the fake mk-mail's tenant counter answers */
    private array $held = ['bytes' => 0, 'messages' => 0, 'counted' => true];

    protected function setUp(): void
    {
        parent::setUp();
        $mail = new FakeMailboxData();
        $mail->usageResponder = fn (array $body): array => isset($body['mailbox_store_ids'])
            ? ['status' => 503, 'body' => ['error' => 'store_unavailable']]
            : ['status' => 200, 'body' => $this->held];
        $this->services->useMailboxData($mail);
    }

    /** @return list<string> */
    private function texts(\DOMXPath $x, string $query): array
    {
        return array_map(static fn (\DOMNode $n): string => trim((string) preg_replace('/\s+/', ' ', (string) $n->textContent)), iterator_to_array($x->query($query) ?: []));
    }

    private function withMail(string $name = 'Acme'): Tenant
    {
        $tenant = $this->tenant($name);
        $this->services->mailDirectory()->addDomain($tenant, 'mail.example.com', Actor::system());
        return $tenant;
    }

    private function cap(Tenant $tenant, ?int $bytes, ?int $messages = null): Tenant
    {
        $current = $this->services->tenantService()->get($this->operatorActor(), $tenant->publicId);
        return $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, $current->version, ['limits' => ['mail_storage_bytes' => $bytes, 'mail_storage_messages' => $messages]]);
    }

    /** @return array<string, mixed> */
    private function limits(Tenant $tenant): array
    {
        return (array) json_decode((string) $this->db->value('SELECT limits FROM tenants WHERE id = ?', [$tenant->id]), true);
    }

    public function testAnOperatorSetsTheCapOnTheTenantsForm(): void
    {
        $tenant = $this->tenant('Acme');
        $op = $this->operatorSession();
        $form = $this->dom($this->browser($op, 'GET', "/tenants/{$tenant->publicId}/edit"));
        self::assertSame(['', ''], [$form->query('//input[@name="mail_storage_bytes"]/@value')->item(0)?->nodeValue, $form->query('//input[@name="mail_storage_messages"]/@value')->item(0)?->nodeValue], 'no cap yet');

        $refused = $this->browser($op, 'POST', "/tenants/{$tenant->publicId}", ['_version' => '1', 'name' => 'Acme', 'status' => 'active', 'mail_storage_bytes' => '1000']);
        self::assertSame(422, $refused->status);
        self::assertStringContainsString('1,048,576', implode(' ', $this->texts($this->dom($refused), '//*[@data-error-for="mail_storage_bytes"]')), 'the refusal is shown on its field');

        // 1 PiB has 16 digits: it goes as a number, not as text the API would refuse.
        $saved = $this->browser($op, 'POST', "/tenants/{$tenant->publicId}", ['_version' => '1', 'name' => 'Acme', 'status' => 'active', 'mail_storage_bytes' => '1125899906842624', 'mail_storage_messages' => '50,000']);
        self::assertSame(303, $saved->status, $saved->body);
        self::assertSame([1125899906842624, 50000], [$this->limits($tenant)['mail_storage_bytes'], $this->limits($tenant)['mail_storage_messages']]);
        $again = $this->dom($this->browser($op, 'GET', "/tenants/{$tenant->publicId}/edit"));
        self::assertSame('1125899906842624', $again->query('//input[@name="mail_storage_bytes"]/@value')->item(0)?->nodeValue);

        self::assertSame(303, $this->browser($op, 'POST', "/tenants/{$tenant->publicId}", ['_version' => '2', 'name' => 'Acme', 'status' => 'active', 'mail_storage_bytes' => '', 'mail_storage_messages' => ''])->status);
        self::assertSame([null, null], [$this->limits($tenant)['mail_storage_bytes'], $this->limits($tenant)['mail_storage_messages']], 'emptied: no cap');
    }

    public function testAParentSetsItsChildsCapAndTheChildsOwnerOnlyReadsIt(): void
    {
        $parent = $this->tenant('Parent Co');
        $parentOwner = $this->signIn($this->member($parent, 'owner', 'owner@parent.example'));
        $base = "/tenants/{$parent->publicId}/children";
        self::assertSame(303, $this->browser($parentOwner, 'POST', $base, ['name' => 'Customer One', 'status' => 'active', 'mail_storage_bytes' => (string) (50 << 30)])->status);
        $child = $this->services->tenantService()->get($this->operatorActor(), (string) $this->db->value("SELECT public_id FROM tenants WHERE name = 'Customer One'"));
        self::assertSame(50 << 30, $child->storageCapBytes());

        $edit = $this->dom($this->browser($parentOwner, 'GET', "$base/{$child->publicId}/edit"));
        self::assertSame((string) (50 << 30), $edit->query('//input[@name="mail_storage_bytes"]/@value')->item(0)?->nodeValue);
        $refused = $this->browser($parentOwner, 'POST', "$base/{$child->publicId}", ['_version' => (string) $child->version, 'name' => 'Customer One', 'status' => 'active', 'mail_storage_messages' => '0']);
        self::assertSame(422, $refused->status);
        self::assertNotSame([], $this->texts($this->dom($refused), '//*[@data-error-for="mail_storage_messages"]'));

        // The child's own owner: no form with the cap, only the figure on Mail defaults, without a link to change it.
        $childOwner = $this->signIn($this->member($child, 'owner', 'owner@child.example'));
        self::assertNotSame(200, $this->browser($childOwner, 'GET', "$base/{$child->publicId}/edit")->status);
        self::assertNotSame(200, $this->browser($childOwner, 'GET', "/tenants/{$child->publicId}/edit")->status);
        $defaults = $this->dom($this->browser($childOwner, 'GET', "/tenants/{$child->publicId}/mail-defaults"));
        self::assertSame(['50 GiB'], $this->texts($defaults, '//*[@data-cap-bytes]'));
        self::assertSame(0, $defaults->query('//input[@name="mail_storage_bytes"]')->length, 'the cap is not a field for the child');
        self::assertSame(0, $defaults->query('//*[@data-edit-cap]')->length);
        self::assertSame(1, $defaults->query('//*[@data-cap-set-by]')->length);
    }

    public function testTheOwnersSetTheDefaultOnMailDefaults(): void
    {
        $tenant = $this->cap($this->withMail(), 20 << 30);
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $list = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/mailboxes"));
        self::assertSame(["/tenants/{$tenant->publicId}/mail-defaults"], array_map(static fn (\DOMNode $n): string => (string) $n->nodeValue, iterator_to_array($list->query('//*[@data-header-link="mail-defaults"]/@href'))));

        $page = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}/mail-defaults"));
        self::assertSame(['Mailboxes'], $this->texts($page, '//*[@data-tenant-tabs]/a[@aria-current="page"]'));
        self::assertSame(['', ''], [$page->query('//input[@name="bytes"]/@value')->item(0)?->nodeValue, $page->query('//input[@name="messages"]/@value')->item(0)?->nodeValue]);
        self::assertSame(['20 GiB'], $this->texts($page, '//*[@data-cap-bytes]'));
        self::assertSame(['No cap'], $this->texts($page, '//*[@data-cap-messages]'));

        $above = $this->browser($owner, 'POST', "/tenants/{$tenant->publicId}/mail-defaults", ['bytes' => (string) (30 << 30), 'messages' => '']);
        self::assertSame(422, $above->status);
        self::assertStringContainsString('cap', implode(' ', $this->texts($this->dom($above), '//*[@data-error-for="bytes"]')), 'above_tenant_cap on its field');
        self::assertSame((string) (30 << 30), $this->dom($above)->query('//input[@name="bytes"]/@value')->item(0)?->nodeValue, 'what was typed stays');

        $saved = $this->browser($owner, 'POST', "/tenants/{$tenant->publicId}/mail-defaults", ['bytes' => '10,737,418,240', 'messages' => '50000']);
        self::assertSame([303, "/tenants/{$tenant->publicId}/mailboxes"], [$saved->status, $saved->headers['Location'] ?? null], $saved->body);
        self::assertSame([10 << 30, 50000], [(int) $this->db->value('SELECT mail_default_quota_bytes FROM tenants WHERE id = ?', [$tenant->id]), (int) $this->db->value('SELECT mail_default_quota_messages FROM tenants WHERE id = ?', [$tenant->id])]);
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action = 'tenant.mail_defaults_changed' AND tenant_id = ?", [$tenant->id]));

        // Emptied: no default.
        self::assertSame(303, $this->browser($owner, 'POST', "/tenants/{$tenant->publicId}/mail-defaults", ['bytes' => '', 'messages' => ''])->status);
        self::assertNull($this->db->value('SELECT mail_default_quota_bytes FROM tenants WHERE id = ?', [$tenant->id]));

        // A viewer reads it and gets no form.
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));
        $read = $this->dom($this->browser($viewer, 'GET', "/tenants/{$tenant->publicId}/mail-defaults"));
        self::assertSame(0, $read->query('//input[@name="bytes"]')->length);
        self::assertSame(['None'], $this->texts($read, '//*[@data-default-bytes]'));
        self::assertSame(403, $this->browser($viewer, 'POST', "/tenants/{$tenant->publicId}/mail-defaults", ['bytes' => '1048576'])->status);
    }

    public function testTheCreateFormNamesTheDefaultAndABlankQuotaTakesIt(): void
    {
        $tenant = $this->withMail();
        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $t = "/tenants/{$tenant->publicId}";
        $none = $this->dom($this->browser($owner, 'GET', "$t/mailboxes/new"));
        self::assertStringContainsString('no default quota', implode(' ', $this->texts($none, '//input[@name="bytes"]/following-sibling::p | //input[@name="bytes"]/../p')));

        self::assertSame(303, $this->browser($owner, 'POST', "$t/mail-defaults", ['bytes' => (string) (10 << 30), 'messages' => ''])->status);
        $form = $this->dom($this->browser($owner, 'GET', "$t/mailboxes/new"));
        self::assertSame('10,737,418,240 (the default)', $form->query('//input[@name="bytes"]/@placeholder')->item(0)?->nodeValue);
        self::assertStringContainsString('10 GiB', implode(' ', $this->texts($form, '//input[@name="bytes"]/../p')));
        $shared = $this->dom($this->browser($owner, 'GET', "$t/shared-mailboxes/new"));
        self::assertSame('10,737,418,240 (the default)', $shared->query('//input[@name="bytes"]/@placeholder')->item(0)?->nodeValue);

        $form = ['password' => 'Plenty-long-and-odd-42', 'messages' => '', 'protocols' => ['imap'], 'state' => 'active', 'per_hour' => '', 'per_day' => ''];
        self::assertSame(303, $this->browser($owner, 'POST', "$t/mailboxes", $form + ['address' => 'one@mail.example.com', 'bytes' => ''])->status);
        self::assertSame(303, $this->browser($owner, 'POST', "$t/mailboxes", $form + ['address' => 'two@mail.example.com', 'bytes' => '1073741824'])->status);
        self::assertSame(
            ['one@mail.example.com' => 10 << 30, 'two@mail.example.com' => 1 << 30],
            array_map('intval', array_column($this->db->rows("SELECT address, quota_bytes FROM mailboxes WHERE tenant_id = ? ORDER BY address", [$tenant->id]), 'quota_bytes', 'address')),
            'blank takes the default; a value is kept as typed',
        );
        self::assertNull($this->db->value("SELECT quota_messages FROM mailboxes WHERE address = 'one@mail.example.com'"), 'no default in messages: none');

        // The edit form: blank is still no limit, and the default is not offered.
        $id = (string) $this->db->value("SELECT public_id FROM mailboxes WHERE address = 'one@mail.example.com'");
        $edit = $this->dom($this->browser($owner, 'GET', "$t/mailboxes/$id/edit"));
        self::assertSame(0, $edit->query('//input[@name="bytes"][@placeholder]')->length);
    }

    public function testTheOperatorsUsagePageHasAStorageColumn(): void
    {
        $tenant = $this->cap($this->withMail(), 100 << 30);
        $this->held = ['bytes' => 95 << 30, 'messages' => 1200, 'counted' => true];
        $this->db->execute("INSERT INTO usage_daily (tenant_id, day, metric, count) VALUES (?, '2026-12-05', 'messages_accepted', 3), (?, '2026-12-04', 'messages_accepted', 2)", [$tenant->id, $tenant->id]);
        $operator = $this->operatorSession();
        $page = $this->dom($this->browser($operator, 'GET', '/usage', query: ['from' => '2026-12-01', 'to' => '2026-12-05']));
        $cells = $this->texts($page, "//tr[@data-tenant='{$tenant->publicId}']/td[@data-storage-column]");
        self::assertSame(['95 GiB of 100 GiB (95 %)', ''], $cells, 'on the tenant\'s newest row only');
        self::assertSame('95', $page->query('//*[@data-storage-now]/@data-storage-now')->item(0)?->nodeValue);

        // the mail server away: not known
        $this->services->useMailboxData(new FakeMailboxData());
        $away = $this->dom($this->browser($operator, 'GET', '/usage', query: ['from' => '2026-12-01', 'to' => '2026-12-05']));
        self::assertSame(['—', ''], $this->texts($away, "//tr[@data-tenant='{$tenant->publicId}']/td[@data-storage-column]"));
    }

    public function testTheUsageTabAndTheDashboardShowTheStorage(): void
    {
        $tenant = $this->cap($this->withMail(), 100 << 30);
        $this->held = ['bytes' => 90 << 30, 'messages' => 1200, 'counted' => true];
        $viewer = $this->signIn($this->member($tenant, 'viewer', 'viewer@example.com'));

        $usage = $this->dom($this->browser($viewer, 'GET', "/tenants/{$tenant->publicId}/usage"));
        self::assertSame(['90 GiB of 100 GiB · 1,200 messages'], $this->texts($usage, '//*[@data-storage-used]'));
        self::assertSame('90', $usage->query('//*[@data-storage-bar]/@aria-valuenow')->item(0)?->nodeValue);
        self::assertSame(1, $usage->query('//*[@data-storage-high]')->length);
        self::assertSame(0, $usage->query('//*[@data-storage-full]')->length);

        $this->held = ['bytes' => 120 << 30, 'messages' => 1200, 'counted' => false];
        $full = $this->dom($this->browser($viewer, 'GET', "/tenants/{$tenant->publicId}/usage"));
        self::assertSame('100', $full->query('//*[@data-storage-bar]/@aria-valuenow')->item(0)?->nodeValue);
        self::assertSame(1, $full->query('//*[@data-storage-full]')->length);
        self::assertSame(1, $full->query('//*[@data-storage-counting]')->length);

        $owner = $this->signIn($this->member($tenant, 'owner', 'owner@example.com'));
        $this->held = ['bytes' => 45 << 30, 'messages' => 1200, 'counted' => true];
        $dashboard = $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}"));
        self::assertSame('45', $dashboard->query('//*[@data-mailbox-storage]/@data-mailbox-storage')->item(0)?->nodeValue);
        self::assertStringContainsString('45 GiB of 100 GiB used', implode(' ', $this->texts($dashboard, '//*[@data-mailbox-storage]')));

        // Without a cap: the figures, no bar, and nothing on the dashboard.
        $this->cap($tenant, null);
        $open = $this->dom($this->browser($viewer, 'GET', "/tenants/{$tenant->publicId}/usage"));
        self::assertSame(1, $open->query('//*[@data-storage-no-cap]')->length);
        self::assertSame(0, $open->query('//*[@data-storage-bar]')->length);
        self::assertSame(0, $this->dom($this->browser($owner, 'GET', "/tenants/{$tenant->publicId}"))->query('//*[@data-mailbox-storage]')->length);
    }

    public function testTheMailDefaultsReadOverTheApiAndMcp(): void
    {
        $tenant = $this->cap($this->tenant('Acme'), 20 << 30);
        $key = $this->key($tenant, [Scope::MAILBOXES_READ])['secret'];
        $read = $this->http('GET', "/v1/tenants/{$tenant->publicId}/mail-defaults", $key);
        self::assertSame(200, $read->status, $read->body);
        $this->assertMatchesResponseSchema('tenants.mail_defaults_get', 200, $read->data());
        self::assertSame([['bytes' => null, 'messages' => null], 20 << 30], [$read->data()['mail_default_quota'], $read->data()['limits']['mail_storage_bytes']]);
        self::assertSame(403, $this->http('GET', "/v1/tenants/{$tenant->publicId}/mail-defaults", $this->key($tenant, [Scope::USAGE_READ])['secret'])->status);
        $other = $this->tenant('Other');
        self::assertSame(404, $this->http('GET', "/v1/tenants/{$other->publicId}/mail-defaults", $key)->status, 'another tenant is out of reach');

        $owner = $this->actorFor($this->member($tenant, 'owner', 'owner@example.com'));
        $tool = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'tenants_mail_defaults_get', 'arguments' => ['tenant' => $tenant->publicId]]], $owner);
        self::assertStringContainsString((string) (20 << 30), (string) json_encode($tool));
    }
}
