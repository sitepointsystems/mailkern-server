<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Logger;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\InternalApi;
use Mailkern\MailServer\Mailbox;
use Mailkern\MailServer\MailStoreErasures;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;

/**
 * The erasure of an erased mailbox's or tenant's mail from mk-mail's store, the control plane's side (work item #1571,
 * S4 of plan #1546): the row is written in the hard delete's own transaction, or not at all with it; mail_store.erase
 * sends each row with its own store ids only, keeps a failed one pending with its attempts and reason, and on erased
 * sets the date, the counts and an audit event that holds no address; mk-mail's cross-check answers known for any
 * store id a row still has.
 */
final class MailStoreErasureTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string MAILBOX_PASSWORD = 'mailkern-mailbox-password';

    private FakeMailboxData $mail;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $this->mail = new FakeMailboxData();
        $this->services->useMailboxData($this->mail);
    }

    /** @return array{tenant: Tenant, mailbox: Mailbox, secret: string} */
    private function mailbox(string $tenantName = 'Erase Co', string $domain = 'mail.example.com', string $local = 'one'): array
    {
        $tenant = $this->tenant($tenantName);
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, $domain, Actor::system());
        $mailbox = $directory->addMailbox($tenant, "$local@$domain", self::MAILBOX_PASSWORD, Actor::system(), 5_000_000, null, ['imap']);
        return ['tenant' => $tenant, 'mailbox' => $mailbox, 'secret' => $this->key($tenant, Scope::ALL)['secret']];
    }

    /** Soft delete, preview and erase the mailbox over the API; the status of the last call. */
    private function hardDelete(Tenant $tenant, Mailbox $mailbox, string $secret): Response
    {
        $path = "/v1/tenants/{$tenant->publicId}/mailboxes/{$mailbox->publicId}";
        self::assertSame(200, $this->http('DELETE', $path, $secret)->status);
        $preview = $this->http('POST', "$path/permanent-delete/preview", $secret);
        self::assertSame(200, $preview->status, $preview->body);
        return $this->http('DELETE', "$path/permanent", $secret, null, ['Mailkern-Confirm' => (string) $preview->data()['confirm_token']]);
    }

    /** @return list<array<string, mixed>> */
    private function rows(): array
    {
        return $this->db->rows('SELECT * FROM mail_store_erasures ORDER BY id');
    }

    private function erasures(): MailStoreErasures
    {
        return $this->services->mailStoreErasures();
    }

    public function testAHardDeleteWritesTheErasureWithItAndThePreviewSaysSo(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox, 'secret' => $secret] = $this->mailbox();
        $path = "/v1/tenants/{$tenant->publicId}/mailboxes/{$mailbox->publicId}";
        $this->http('DELETE', $path, $secret);
        $preview = $this->http('POST', "$path/permanent-delete/preview", $secret);
        $line = array_values(array_filter($preview->data()['will_delete'], static fn (array $d): bool => $d['type'] === 'mail_store'))[0] ?? null;
        self::assertNotNull($line, $preview->body);
        self::assertStringContainsString('erased from the mail server within minutes', (string) $line['description']);
        self::assertStringContainsString('14 days', (string) $line['description']);
        $erased = $this->http('DELETE', "$path/permanent", $secret, null, ['Mailkern-Confirm' => (string) $preview->data()['confirm_token']]);
        self::assertSame(204, $erased->status, $erased->body);

        $rows = $this->rows();
        self::assertCount(1, $rows);
        $row = $rows[0];
        self::assertSame([$tenant->id, $mailbox->tenantStoreId, $mailbox->storeId, 'mailbox', $mailbox->publicId, null], [(int) $row['tenant_id'], $row['tenant_store_id'], $row['mailbox_store_id'], $row['kind'], $row['target_public_id'], $row['done_at']]);
        self::assertMatchesRegularExpression('/^era_[0-9A-HJKMNP-TV-Z]{26}$/', (string) $row['public_id']);
        self::assertStringNotContainsString('one@', (string) json_encode($row));
        self::assertNull($this->db->value('SELECT id FROM mailboxes WHERE id = ?', [$mailbox->id]));
    }

    public function testAFailingInsertOfTheErasureLeavesTheMailboxInPlace(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox, 'secret' => $secret] = $this->mailbox();
        $this->db->execute('ALTER TABLE mail_store_erasures RENAME TO mail_store_erasures_away');
        try {
            $erased = $this->hardDelete($tenant, $mailbox, $secret);
        } finally {
            $this->db->execute('ALTER TABLE mail_store_erasures_away RENAME TO mail_store_erasures');
        }
        self::assertSame(500, $erased->status, $erased->body);
        self::assertSame($mailbox->id, (int) $this->db->value('SELECT id FROM mailboxes WHERE id = ?', [$mailbox->id]), 'The mailbox row went without its erasure.');
        self::assertSame([], $this->rows());
    }

    public function testAFailingMailServerKeepsTheErasurePendingWithItsReason(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox, 'secret' => $secret] = $this->mailbox();
        self::assertSame(204, $this->hardDelete($tenant, $mailbox, $secret)->status);

        $this->mail->fail = true;
        self::assertSame(['sent' => 1, 'erased' => 0, 'failed' => 1], $this->erasures()->runDue());
        $row = $this->rows()[0];
        self::assertSame([1, 'unavailable', null], [(int) $row['attempts'], $row['last_error'], $row['done_at']]);
        // the pause: nothing is due until a minute has passed
        $this->mail->fail = false;
        self::assertSame(['sent' => 0, 'erased' => 0, 'failed' => 0], $this->erasures()->runDue());

        $this->clock->advance('PT61S');
        $this->mail->answer('erasures', 409, ['code' => 'on_hold', 'status' => 409]);
        self::assertSame(1, $this->erasures()->runDue()['failed']);
        $row = $this->rows()[0];
        self::assertSame([2, 'on_hold'], [(int) $row['attempts'], $row['last_error']]);
        self::assertSame(0, $this->erasures()->late());
        // the second pause is two minutes; an hour after the request it is worth a look
        $this->clock->advance('PT61S');
        self::assertSame(0, $this->erasures()->runDue()['sent']);
        $this->clock->advance('PT1H');
        self::assertSame(1, $this->erasures()->late());
        // the dashboard's operation: operators only, a count only
        self::assertSame(403, $this->http('GET', '/v1/mail-store-erasures/late', $secret)->status);
        $late = $this->httpAs($this->operatorSession(), 'GET', '/v1/mail-store-erasures/late');
        self::assertSame(200, $late->status, $late->body);
        self::assertSame(['object' => 'mail_store_erasures_late', 'late' => 1, 'late_after_seconds' => 3600], $late->data());

        // under way, then done
        $this->mail->answer('erasures', 200, ['state' => 'erasing']);
        self::assertSame(['sent' => 1, 'erased' => 0, 'failed' => 0], $this->erasures()->runDue());
        $this->clock->advance('PT61S');
        $this->mail->answer('erasures', 200, ['state' => 'erased', 'counts' => ['messages' => 4, 'bytes' => 1200, 'folders' => 6, 'quarantined' => 1, 'calendar_objects' => 2, 'contacts' => 3, 'seconds' => 0.25, 'subject' => 'never kept']]);
        self::assertSame(['sent' => 1, 'erased' => 1, 'failed' => 0], $this->erasures()->runDue());
        $row = $this->rows()[0];
        self::assertNotNull($row['done_at']);
        self::assertSame(['messages' => 4, 'bytes' => 1200, 'folders' => 6, 'quarantined' => 1, 'calendar_objects' => 2, 'contacts' => 3, 'seconds' => 0.25], json_decode((string) $row['counts'], true));
        self::assertSame(0, $this->erasures()->late());
        self::assertSame(0, $this->erasures()->runDue()['sent'], 'Done is not sent again.');

        // what mk-mail was sent: the erasure's id and its own store ids, nothing else
        $sent = array_values(array_filter($this->mail->calls, static fn (array $c): bool => $c[0] === 'erasures'));
        self::assertSame(['id' => $row['public_id'], 'tenant_store_id' => $mailbox->tenantStoreId, 'mailbox_store_id' => $mailbox->storeId], $sent[0][1]);

        $audit = $this->db->row("SELECT * FROM audit_events WHERE action = 'mailbox.store_erased'");
        self::assertNotNull($audit);
        self::assertSame([$tenant->id, 'system', 'mailbox', $mailbox->publicId], [(int) $audit['tenant_id'], $audit['actor_type'], $audit['target_type'], $audit['target_public_id']]);
        $detail = json_decode((string) $audit['detail'], true);
        self::assertSame($row['public_id'], $detail['erasure']);
        self::assertSame(4, $detail['counts']['messages']);
        self::assertStringNotContainsString($mailbox->address, (string) $audit['detail']);
        self::assertStringNotContainsString('one@', (string) $audit['detail']);
        self::assertStringNotContainsString('never kept', (string) $audit['detail']);
    }

    public function testEachErasureIsSentWithItsOwnTenantsIdsOnly(): void
    {
        $a = $this->mailbox('First Co', 'first.example.com');
        $b = $this->mailbox('Second Co', 'second.example.com');
        self::assertSame(204, $this->hardDelete($a['tenant'], $a['mailbox'], $a['secret'])->status);
        self::assertSame(204, $this->hardDelete($b['tenant'], $b['mailbox'], $b['secret'])->status);
        $this->mail->responder = static fn (string $call, array $body): array => ['status' => 200, 'body' => ['state' => 'erased', 'counts' => ['messages' => 1]]];
        self::assertSame(2, $this->erasures()->runDue()['erased']);
        $byId = array_column($this->rows(), null, 'public_id');
        foreach ($this->mail->calls as [$call, $body]) {
            $row = $byId[$body['id']];
            self::assertSame([$row['tenant_store_id'], $row['mailbox_store_id']], [$body['tenant_store_id'], $body['mailbox_store_id']]);
        }
        self::assertNotSame($a['mailbox']->tenantStoreId, $b['mailbox']->tenantStoreId);
        foreach ([$a, $b] as $x) {
            $events = $this->db->rows("SELECT target_public_id FROM audit_events WHERE action = 'mailbox.store_erased' AND tenant_id = ?", [$x['tenant']->id]);
            self::assertSame([$x['mailbox']->publicId], array_column($events, 'target_public_id'), 'An erasure is audited in its own tenant only.');
        }
    }

    public function testATenantsErasureIsWrittenWithItAndAuditedOnThePlatform(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox] = $this->mailbox();
        $store = $mailbox->tenantStoreId;
        $owner = $this->operatorActor();
        $tenants = $this->services->tenantService();
        $tenants->delete($owner, $tenant->publicId);
        $preview = $tenants->previewHardDelete($owner, $tenant->publicId);
        $tenants->hardDelete($owner, $tenant->publicId, (string) $preview['confirm_token']);
        $rows = $this->rows();
        self::assertCount(1, $rows);
        self::assertSame([null, $store, null, 'tenant', $tenant->publicId], [$rows[0]['tenant_id'], $rows[0]['tenant_store_id'], $rows[0]['mailbox_store_id'], $rows[0]['kind'], $rows[0]['target_public_id']]);
        $this->mail->answer('erasures', 200, ['state' => 'erased', 'counts' => ['messages' => 9]]);
        self::assertSame(1, $this->erasures()->runDue()['erased']);
        self::assertSame(['id' => $rows[0]['public_id'], 'tenant_store_id' => $store, 'mailbox_store_id' => null], $this->mail->calls[count($this->mail->calls) - 1][1]);
        $audit = $this->db->row("SELECT * FROM audit_events WHERE action = 'tenant.store_erased'");
        self::assertNotNull($audit);
        self::assertSame([null, 'tenant', $tenant->publicId], [$audit['tenant_id'], $audit['target_type'], $audit['target_public_id']]);
    }

    public function testNothingIsSentWithoutTheMailServer(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox, 'secret' => $secret] = $this->mailbox();
        self::assertSame(204, $this->hardDelete($tenant, $mailbox, $secret)->status);
        $without = new MailStoreErasures($this->db, $this->clock, $this->services->audit(), null, new Logger());
        self::assertSame(['sent' => 0, 'erased' => 0, 'failed' => 0], $without->runDue());
        self::assertSame(0, (int) $this->rows()[0]['attempts']);
    }

    public function testTheCrossCheckAnswersKnownForEveryStoreIdARowStillHas(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox, 'secret' => $secret] = $this->mailbox();
        $spec = new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml');
        $ask = function (string $path) use ($spec): string {
            $r = $this->services->httpKernel()->handle(new Request('GET', $path, 'int-' . bin2hex(random_bytes(4)), ['authorization' => 'Bearer ' . self::TOKEN], [], '', [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
            self::assertSame(200, $r->status, $r->body);
            $op = str_contains(substr($path, strlen('/internal/v1/store-ids/')), '/') ? 'internalStoreMailboxKnown' : 'internalStoreTenantKnown';
            self::assertSame([], (new SchemaValidator())->errors(json_decode($r->body, false, 512, JSON_THROW_ON_ERROR), $spec->operation($op)->responses['200'] ?? []));
            return (string) json_decode($r->body, true)['state'];
        };
        $other = '00000000-0000-4000-8000-000000000000';
        self::assertSame('known', $ask("/internal/v1/store-ids/{$mailbox->tenantStoreId}"));
        self::assertSame('known', $ask("/internal/v1/store-ids/{$mailbox->tenantStoreId}/{$mailbox->storeId}"));
        self::assertSame('unknown', $ask("/internal/v1/store-ids/$other"));
        self::assertSame('unknown', $ask("/internal/v1/store-ids/{$mailbox->tenantStoreId}/$other"));
        self::assertSame('known', $ask('/internal/v1/store-ids/not-a-store-id'), 'An id out of its form is never unknown.');
        // soft-deleted: still known; erased: unknown
        $path = "/v1/tenants/{$tenant->publicId}/mailboxes/{$mailbox->publicId}";
        $this->http('DELETE', $path, $secret);
        self::assertSame('known', $ask("/internal/v1/store-ids/{$mailbox->tenantStoreId}/{$mailbox->storeId}"));
        $preview = $this->http('POST', "$path/permanent-delete/preview", $secret);
        $this->http('DELETE', "$path/permanent", $secret, null, ['Mailkern-Confirm' => (string) $preview->data()['confirm_token']]);
        self::assertSame('unknown', $ask("/internal/v1/store-ids/{$mailbox->tenantStoreId}/{$mailbox->storeId}"));
        self::assertSame('known', $ask("/internal/v1/store-ids/{$mailbox->tenantStoreId}"));
    }

    public function testTheListOfErasedStoreIdsHoldsIdsOnly(): void
    {
        ['tenant' => $tenant, 'mailbox' => $mailbox, 'secret' => $secret] = $this->mailbox();
        self::assertSame([], $this->erasures()->erasedStoreIds());
        self::assertSame(204, $this->hardDelete($tenant, $mailbox, $secret)->status);
        $list = $this->erasures()->erasedStoreIds();
        self::assertSame([['tenant_store_id' => $mailbox->tenantStoreId, 'mailbox_store_id' => $mailbox->storeId]], $list);
        // the form mk-admin restore -erased reads (store.ParseErasedIDs)
        $json = json_encode(['erased' => $list], JSON_THROW_ON_ERROR);
        self::assertMatchesRegularExpression('/^\{"erased":\[\{"tenant_store_id":"[0-9a-f-]{36}","mailbox_store_id":"[0-9a-f-]{36}"\}\]\}$/', $json);
        self::assertStringNotContainsString('@', $json);
    }

    public function testTheTaskRunsEveryMinute(): void
    {
        $names = [];
        foreach ((fn (): array => $this->tasks)->call($this->services->scheduler()) as $task) {
            $names[$task->name()] = $task->intervalSeconds();
        }
        self::assertSame(60, $names['mail_store.erase'] ?? null);
    }
}
