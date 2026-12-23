<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\MailServer\QuarantineService;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeHeldMail;

/**
 * The quarantine's cap per tenant (#1549, MAILSERVER.md section 4): the operator-only limit quarantine_bytes, the
 * effective cap in the answer mk-mail gets, the oldest held copies evicted above it (through mk-mail's internal API, a
 * fake here), and the usage the list answers.
 */
final class QuarantineCapTest extends AppTestCase
{
    private FakeHeldMail $mail;

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeHeldMail();
        $this->services->useHeldMail($this->mail);
    }

    public function testTheLimitIsAnOperatorsAndTheAnswerCarriesTheEffectiveCap(): void
    {
        $parent = $this->tenant('Parent');
        $this->mailbox($parent, 'parent.example');
        $answer = fn (string $address): mixed => $this->services->mailDirectory()->recipient($address)?->toInternal()['quarantine_cap_bytes'];
        self::assertSame(Tenant::QUARANTINE_CAP_DEFAULT, $answer('inbox@parent.example'), 'none of its own: the platform default');
        self::assertNull($parent->toApi()['limits']['quarantine_bytes']);

        // an operator sets it; the range is 1 MiB to 1 TiB
        $updated = $this->services->tenantService()->update($this->operatorActor(), $parent->publicId, $parent->version, ['limits' => ['quarantine_bytes' => 5 << 20]]);
        self::assertSame(5 << 20, $updated->toApi()['limits']['quarantine_bytes']);
        self::assertSame(5 << 20, $answer('inbox@parent.example'));
        foreach ([0, (1 << 20) - 1, 2 << 40, '1048576', 1.5] as $bad) {
            $this->assertRefused(fn () => $this->services->tenantService()->update($this->operatorActor(), $parent->publicId, $updated->version, ['limits' => ['quarantine_bytes' => $bad]]), 422, 'validation_failed');
        }

        // a parent's key on its child: may not set it, keeps it when leaving it out, and the child never takes the parent's
        $secret = $this->key($parent, [Scope::TENANTS_READ, Scope::TENANTS_WRITE], 'Parent key')['secret'];
        $base = "/v1/tenants/{$parent->publicId}/children";
        $refused = $this->http('POST', $base, $secret, ['name' => 'Child', 'limits' => ['quarantine_bytes' => 2 << 20]]);
        self::assertSame([403, 'operator_required'], [$refused->status, $refused->data()['code'] ?? null], $refused->body);
        $created = $this->http('POST', $base, $secret, ['name' => 'Child', 'limits' => ['daily_messages' => 100]]);
        self::assertSame(201, $created->status, $created->body);
        $child = $this->services->tenantRepository()->find((string) $created->data()['id']) ?? self::fail('no child');
        $this->mailbox($child, 'child.example');
        self::assertSame(Tenant::QUARANTINE_CAP_DEFAULT, $answer('inbox@child.example'), 'a child does not share its parent\'s cap');

        $child = $this->services->tenantService()->update($this->operatorActor(), $child->publicId, $child->version, ['limits' => ['daily_messages' => 100, 'quarantine_bytes' => 3 << 20]]);
        $patch = $this->http('PATCH', "$base/{$child->publicId}", $secret, ['limits' => ['daily_messages' => 50]], ['If-Match' => '"v' . $child->version . '"']);
        self::assertSame(200, $patch->status, $patch->body);
        self::assertSame(['daily_messages' => 50, 'quarantine_bytes' => 3 << 20, 'mail_storage_bytes' => null, 'mail_storage_messages' => null], $patch->data()['limits'], 'left out: kept');
        $raise = $this->http('PATCH', "$base/{$child->publicId}", $secret, ['limits' => ['daily_messages' => 50, 'quarantine_bytes' => 1 << 30]], ['If-Match' => '"v' . ($child->version + 1) . '"']);
        self::assertSame([403, 'operator_required'], [$raise->status, $raise->data()['code'] ?? null], $raise->body);
        $same = $this->http('PATCH', "$base/{$child->publicId}", $secret, ['limits' => ['daily_messages' => 40, 'quarantine_bytes' => 3 << 20]], ['If-Match' => '"v' . ($child->version + 1) . '"']);
        self::assertSame(200, $same->status, 'the value it has may be sent back: ' . $same->body);
        self::assertSame(3 << 20, $answer('inbox@child.example'));
    }

    /**
     * Over the cap by three copies, the three oldest are evicted and a newer one stays; mk-mail away marks nothing
     * and the next run evicts; under the cap mk-mail is not asked.
     */
    public function testTrimEvictsTheOldestAboveTheCap(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant, 'lists.example');
        $tenant = $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, $tenant->version, ['limits' => ['quarantine_bytes' => 1 << 20]]);
        for ($i = 1; $i <= 5; $i++) {
            $this->held($tenant, $mailbox, "tr_ABCDEFGHIJKLMNOPQRSTUVWXA" . chr(65 + $i) . ".1", str_repeat(dechex($i) . 'a', 16), 300_000);
            $this->tick();
        }
        self::assertSame(5, (int) $this->db->value('SELECT COUNT(*) FROM mail_quarantine WHERE tenant_id = ?', [$tenant->id]));
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM jobs WHERE type = ? AND state = 'queued' AND tenant_id = ?", [QuarantineService::TRIM_JOB, $tenant->id]), 'one trim queued at a time per tenant: ' . json_encode($this->db->rows('SELECT type, state, tenant_id, unique_key FROM jobs')));
        $quarantine = $this->services->quarantineService();
        $states = fn (): array => array_map('strval', $this->db->column('SELECT state FROM mail_quarantine ORDER BY held_at, id'));

        // 1,500,000 held, 1,048,576 the cap: two must go (the oldest), the three newer stay
        $this->mail->fail = true;
        self::assertSame(0, $quarantine->trim($tenant));
        self::assertSame(['held', 'held', 'held', 'held', 'held'], $states(), 'mk-mail away: nothing is marked');
        $this->mail->fail = false;
        $this->mail->responder = static fn (): array => ['status' => 200, 'body' => ['deleted' => true]];
        self::assertSame(2, $quarantine->trim($tenant));
        self::assertSame(['evicted', 'evicted', 'held', 'held', 'held'], $states());
        self::assertSame([QuarantineService::EVICTED_BY], array_values(array_unique(array_map('strval', $this->db->column("SELECT decided_by_label FROM mail_quarantine WHERE state = 'evicted'")))));
        self::assertSame(['delete', 'delete'], array_column($this->mail->calls, 0));

        // under the cap now: mk-mail is not asked
        $this->mail->calls = [];
        self::assertSame(0, $quarantine->trim($tenant));
        self::assertSame([], $this->mail->calls);

        // the hourly run trims too, and counts it in the purge record
        $this->held($tenant, $mailbox, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXAZ.1', str_repeat('6a', 16), 300_000);
        $counts = $this->services->retentionPurge()->purgeTenant($this->services->tenantRepository()->byId($tenant->id) ?? self::fail('no tenant'));
        self::assertSame(1, $counts['quarantine_evicted']);

        // the queued job's way in: a tenant that is gone trims nothing
        self::assertSame(0, $quarantine->trimTenant($tenant->id));
        self::assertSame(0, $quarantine->trimTenant(999_999));

        // the list answers the usage of held copies only, and shows evicted ones by state
        $key = $this->key($tenant, [Scope::QUARANTINE_READ], 'Quarantine key');
        $list = $this->http('GET', "/v1/tenants/{$tenant->publicId}/quarantine", $key['secret']);
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatchesResponseSchema('quarantine.list', 200, $list->data());
        self::assertSame(['bytes' => 900_000, 'messages' => 3, 'cap_bytes' => 1 << 20], $list->data()['usage']);
        $evicted = $this->http('GET', "/v1/tenants/{$tenant->publicId}/quarantine", $key['secret'], query: ['state' => 'evicted']);
        $this->assertMatchesResponseSchema('quarantine.list', 200, $evicted->data());
        self::assertCount(3, $evicted->data()['data']);
        self::assertSame(['bytes' => 900_000, 'messages' => 3, 'cap_bytes' => 1 << 20], $evicted->data()['usage'], 'the usage does not follow the filter');
    }

    /** More than a batch over: at most EXPIRE_BATCH evicted in one run, the rest in the next. */
    public function testOneRunEvictsAtMostABatch(): void
    {
        $tenant = $this->tenant('Acme');
        $mailbox = $this->mailbox($tenant, 'lists.example');
        $tenant = $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, $tenant->version, ['limits' => ['quarantine_bytes' => 1 << 20]]);
        $mailboxId = (int) $this->db->value('SELECT id FROM mailboxes WHERE public_id = ?', [$mailbox]);
        for ($i = 0; $i < QuarantineService::EXPIRE_BATCH + 50; $i++) {
            $this->db->insert('mail_quarantine', ['public_id' => 'hld_' . str_pad((string) $i, 26, '0', STR_PAD_LEFT), 'tenant_id' => $tenant->id, 'mailbox_id' => $mailboxId,
                'trace_id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.' . $i, 'seq' => (1 << 20) + 1, 'blob_id' => str_pad(dechex($i), 32, '0', STR_PAD_LEFT), 'size' => 1 << 20,
                'verdict' => 'quarantine', 'held_at' => '2026-12-07 10:00:00.000000', 'state' => 'held']);
        }
        $this->mail->responder = static fn (): array => ['status' => 200, 'body' => ['deleted' => true]];
        self::assertSame(QuarantineService::EXPIRE_BATCH, $this->services->quarantineService()->trim($tenant));
        self::assertSame(49, $this->services->quarantineService()->trim($tenant), 'down to the cap: one copy of 1 MiB stays');
        self::assertSame(1, (int) $this->db->value("SELECT COUNT(*) FROM mail_quarantine WHERE state = 'held'"));
    }

    /** K5: the read-only count before the deploy names tenants over their cap and by how much, never an address. */
    public function testTheUsageReportCountsAndChangesNothing(): void
    {
        $small = $this->tenant('Small');
        $smallBox = $this->mailbox($small, 'small.example');
        $small = $this->services->tenantService()->update($this->operatorActor(), $small->publicId, $small->version, ['limits' => ['quarantine_bytes' => 1 << 20]]);
        $roomy = $this->tenant('Roomy');
        $roomyBox = $this->mailbox($roomy, 'roomy.example');
        $this->held($small, $smallBox, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXAA.1', str_repeat('1a', 16), 800_000);
        $this->held($small, $smallBox, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXAB.1', str_repeat('2a', 16), 800_000);
        $this->held($roomy, $roomyBox, 'tr_ABCDEFGHIJKLMNOPQRSTUVWXAC.1', str_repeat('3a', 16), 800_000);

        $report = $this->services->quarantineService()->usageReport();
        self::assertSame(['tenants' => 2, 'over' => 1, 'over_bytes' => 1_600_000 - (1 << 20),
            'rows' => [['tenant' => $small->publicId, 'bytes' => 1_600_000, 'messages' => 2, 'cap_bytes' => 1 << 20, 'over_bytes' => 1_600_000 - (1 << 20)]]], $report);
        $text = implode('', QuarantineService::usageReportLines($report));
        self::assertStringContainsString("Over their quarantine cap: 1,", $text);
        self::assertStringContainsString($small->publicId, $text);
        self::assertStringNotContainsString('@', $text, 'no address');
        self::assertStringNotContainsString('.example', $text, 'no domain');
        self::assertSame([], $this->mail->calls, 'mk-mail is not asked');
        self::assertSame(3, (int) $this->db->value("SELECT COUNT(*) FROM mail_quarantine WHERE state = 'held'"), 'nothing changed');
    }

    /** A live mailbox inbox@<domain> of the tenant; returns its public id. */
    private function mailbox(Tenant $tenant, string $domain): string
    {
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, $domain, Actor::system());
        $directory->addMailbox($tenant, "inbox@$domain", 'mailkern-mailbox-password', Actor::system());
        return (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ["inbox@$domain"]);
    }

    /** The quarantined event mk-mail posts for a copy it held for the mailbox. */
    private function held(Tenant $tenant, string $mailbox, string $trace, string $blob, int $size): void
    {
        $store = (string) $this->db->value('SELECT store_id FROM mailboxes WHERE public_id = ?', [$mailbox]);
        $this->services->mailTrace()->ingest([
            (object) ['trace_id' => $trace, 'seq' => (1 << 20) + 1, 'at' => $this->clock->now()->format('Y-m-d\TH:i:s\Z'), 'event' => 'quarantined', 'tenant' => $tenant->publicId,
                'data' => (object) ['mailbox' => $store, 'blob' => $blob, 'blob_size' => $size, 'verdict' => 'quarantine']],
        ]);
    }
}
