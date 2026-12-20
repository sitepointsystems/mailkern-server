<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Ids;
use Mailkern\Kernel\Json;
use Mailkern\Kernel\Logger;
use Mailkern\Tenancy\Actor;

/**
 * The erasure of an erased mailbox's or tenant's mail from mk-mail's store (work items #1546 and #1571, slice S4;
 * docs/MAILSERVER.md, section 2, "Retention and erasure").
 *
 * - forMailbox and forTenant write a row of mail_store_erasures in the same transaction that erases the rows of a
 *   mailbox, a shared mailbox or a tenant, before they go: so the store ids are never lost with the row. A mailbox's
 *   linked accounts go with it, and so do their copies in the store, each a row of its own.
 * - runDue (the scheduled task mail_store.erase, every minute) sends up to BATCH pending rows to mk-mail
 *   (POST /internal/v1/erasures), each with its own store ids only. Erased: done_at and the counts are set and the
 *   audit gets mailbox.store_erased (in the tenant's trail while the tenant exists) or tenant.store_erased (the
 *   platform's), by the system. Anything else: the row stays pending, attempts and last_error say why, and the next
 *   try waits from one minute, doubled each time, to one hour. Without MAILSERVER_URL nothing is sent.
 * - storeIdKnown answers mk-mail's cross-check (GET /internal/v1/store-ids/...): an id any tenant, mailbox or linked
 *   account still has, live or soft-deleted, is known, and mk-mail erases nothing under it.
 *
 * Nothing here holds or logs an address, a name or a subject: store ids, public ids, dates and counts.
 */
final class MailStoreErasures
{
    public const string PREFIX = 'era';
    /** mk-mail's call, under /internal/v1/. */
    public const string CALL = 'erasures';
    public const int BATCH = 20;
    public const int RUN_EVERY_SECONDS = 60;
    public const int FIRST_RETRY_SECONDS = 60;
    public const int MAX_RETRY_SECONDS = 3600;
    /** A pending erasure older than this is worth a look on the platform dashboard. */
    public const int LATE_AFTER_SECONDS = 3600;
    /** The counts mk-mail answers, each a number. */
    public const array COUNTS = ['messages', 'bytes', 'folders', 'quarantined', 'calendar_objects', 'contacts', 'seconds'];

    private const string STORE_ID = '/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/';

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly AuditLog $audit,
        private readonly ?MailboxData $mail,
        private readonly Logger $log,
    ) {
    }

    /**
     * The erasure of a mailbox's (or a shared mailbox's) store, and of its linked accounts' copies: call it in the
     * transaction that erases the row, before the row goes. A tenant without a mail store has nothing to erase.
     */
    public function forMailbox(int $tenantId, int $mailboxId): void
    {
        $row = $this->db->row('SELECT m.public_id, m.store_id, t.mail_store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.id = ? AND m.tenant_id = ?', [$mailboxId, $tenantId]);
        if ($row === null || !self::storeId($row['mail_store_id'] ?? null) || !self::storeId($row['store_id'] ?? null)) {
            return;
        }
        $this->insert($tenantId, (string) $row['mail_store_id'], (string) $row['store_id'], 'mailbox', (string) $row['public_id']);
        foreach ($this->db->rows('SELECT public_id, store_id FROM linked_accounts WHERE mailbox_id = ? AND tenant_id = ?', [$mailboxId, $tenantId]) as $copy) {
            if (self::storeId($copy['store_id'] ?? null)) {
                $this->insert($tenantId, (string) $row['mail_store_id'], (string) $copy['store_id'], 'mailbox', (string) $copy['public_id']);
            }
        }
    }

    /** The erasure of a whole tenant's store: call it in the transaction that erases the tenant, before it goes. */
    public function forTenant(int $tenantId): void
    {
        $row = $this->db->row('SELECT public_id, mail_store_id FROM tenants WHERE id = ?', [$tenantId]);
        if ($row === null || !self::storeId($row['mail_store_id'] ?? null)) {
            return;
        }
        $this->insert(null, (string) $row['mail_store_id'], null, 'tenant', (string) $row['public_id']);
    }

    private function insert(?int $tenantId, string $tenantStore, ?string $mailboxStore, string $kind, string $target): void
    {
        $now = $this->db->now();
        $this->db->insert('mail_store_erasures', [
            'public_id' => Ids::make(self::PREFIX, $this->clock->now()),
            'tenant_id' => $tenantId,
            'tenant_store_id' => $tenantStore,
            'mailbox_store_id' => $mailboxStore,
            'kind' => $kind,
            'target_public_id' => $target,
            'requested_at' => $now,
            'next_attempt_at' => $now,
            'attempts' => 0,
        ]);
    }

    /**
     * Sends the pending erasures that are due to mk-mail.
     *
     * @return array{sent: int, erased: int, failed: int}
     */
    public function runDue(): array
    {
        $done = ['sent' => 0, 'erased' => 0, 'failed' => 0];
        $due = $this->db->rows('SELECT id, public_id, tenant_id, tenant_store_id, mailbox_store_id, kind, target_public_id, attempts FROM mail_store_erasures WHERE done_at IS NULL AND next_attempt_at <= ? ORDER BY next_attempt_at, id LIMIT ' . self::BATCH, [$this->db->now()]);
        if ($due === []) {
            return $done;
        }
        if ($this->mail === null) {
            $this->log->warning('mail store erasures wait: MAILSERVER_URL is not set, so mk-mail cannot be asked', ['pending' => count($due)]);
            return $done;
        }
        foreach ($due as $row) {
            $done['sent']++;
            $answer = $this->send($row);
            if ($answer['erased']) {
                $this->finish($row, $answer['counts']);
                $done['erased']++;
            } else {
                $this->postpone($row, $answer['error']);
                $done['failed'] += $answer['error'] === null ? 0 : 1;
            }
        }
        return $done;
    }

    /**
     * One erasure sent to mk-mail.
     *
     * @param array<string, mixed> $row
     * @return array{erased: bool, counts: array<string, int|float>, error: ?string}
     */
    private function send(array $row): array
    {
        if ($this->mail === null) {
            return ['erased' => false, 'counts' => [], 'error' => 'unavailable'];
        }
        try {
            ['status' => $status, 'body' => $body] = $this->mail->post(self::CALL, [
                'id' => (string) $row['public_id'],
                'tenant_store_id' => (string) $row['tenant_store_id'],
                'mailbox_store_id' => $row['mailbox_store_id'] === null ? null : (string) $row['mailbox_store_id'],
            ]);
        } catch (MailServerUnavailable) {
            return ['erased' => false, 'counts' => [], 'error' => 'unavailable'];
        }
        if ($status === 200 && ($body['state'] ?? null) === 'erased') {
            return ['erased' => true, 'counts' => self::counts($body['counts'] ?? null), 'error' => null];
        }
        if ($status === 200 && ($body['state'] ?? null) === 'erasing') {
            return ['erased' => false, 'counts' => [], 'error' => null]; // under way: asked again in a minute
        }
        $code = is_string($body['code'] ?? null) && preg_match('/^[a-z_]{1,48}$/', $body['code']) === 1 ? $body['code'] : 'status_' . $status;
        $this->log->warning('a mail store erasure was not done by mk-mail', ['erasure' => (string) $row['public_id'], 'status' => $status, 'code' => $code]);
        return ['erased' => false, 'counts' => [], 'error' => $code];
    }

    /**
     * The counts as mk-mail answered them: the known ones, each a number, nothing else.
     *
     * @return array<string, int|float>
     */
    private static function counts(mixed $counts): array
    {
        $out = [];
        foreach (self::COUNTS as $k) {
            $v = is_array($counts) ? ($counts[$k] ?? null) : null;
            if (is_int($v) && $v >= 0) {
                $out[$k] = $v;
            } elseif (is_float($v) && $v >= 0) {
                $out[$k] = $k === 'seconds' ? round($v, 3) : (int) $v;
            }
        }
        return $out;
    }

    /**
     * Done: the date and counts, and the audit event, in one transaction.
     *
     * @param array<string, mixed> $row
     * @param array<string, int|float> $counts
     */
    private function finish(array $row, array $counts): void
    {
        $this->db->transaction(function () use ($row, $counts): void {
            $this->db->execute('UPDATE mail_store_erasures SET done_at = ?, counts = ?, attempts = attempts + 1, last_error = NULL WHERE id = ? AND done_at IS NULL', [$this->db->now(), Json::encode((object) $counts), (int) $row['id']]);
            $detail = ['erasure' => (string) $row['public_id'], 'counts' => (object) $counts];
            if ($row['kind'] === 'tenant') {
                $this->audit->record(Actor::system(), null, 'tenant.store_erased', 'tenant', (string) $row['target_public_id'], $detail);
                return;
            }
            // in the tenant's trail while the tenant exists; mailbox.erased there already names the address
            $tenantId = $this->db->value('SELECT tenant_id FROM mail_store_erasures WHERE id = ?', [(int) $row['id']]);
            if ($tenantId !== null && $tenantId !== false) {
                $type = str_starts_with((string) $row['target_public_id'], 'lnk_') ? 'linked_account' : 'mailbox';
                $this->audit->record(Actor::system(), (int) $tenantId, 'mailbox.store_erased', $type, (string) $row['target_public_id'], $detail);
            }
        });
    }

    /** @param array<string, mixed> $row */
    private function postpone(array $row, ?string $error): void
    {
        if ($error === null) {
            $this->db->execute('UPDATE mail_store_erasures SET next_attempt_at = ? WHERE id = ?', [$this->db->format($this->clock->now()->modify('+' . self::FIRST_RETRY_SECONDS . ' seconds')), (int) $row['id']]);
            return;
        }
        $attempts = (int) $row['attempts'] + 1;
        $pause = min(self::MAX_RETRY_SECONDS, self::FIRST_RETRY_SECONDS * (2 ** min($attempts - 1, 6)));
        $this->db->execute('UPDATE mail_store_erasures SET attempts = ?, last_error = ?, next_attempt_at = ? WHERE id = ?', [$attempts, $error, $this->db->format($this->clock->now()->modify("+$pause seconds")), (int) $row['id']]);
    }

    /**
     * Whether a store id is still known: the tenant's, or with $mailbox the mailbox's, by any tenant, mailbox or
     * linked account, live or soft-deleted. Ids not in their form are known, so nothing is erased on them.
     */
    public function storeIdKnown(string $tenant, ?string $mailbox): bool
    {
        return self::storeIdKnownIn($this->db, $tenant, $mailbox);
    }

    /** storeIdKnown over a connection: what the internal API answers. */
    public static function storeIdKnownIn(Connection $db, string $tenant, ?string $mailbox): bool
    {
        if (!self::storeId($tenant) || ($mailbox !== null && !self::storeId($mailbox))) {
            return true;
        }
        if ($mailbox === null) {
            return $db->value('SELECT 1 FROM tenants WHERE mail_store_id = ? LIMIT 1', [$tenant]) !== null;
        }
        return $db->value('SELECT 1 FROM mailboxes WHERE store_id = ? UNION ALL SELECT 1 FROM linked_accounts WHERE store_id = ? LIMIT 1', [$mailbox, $mailbox]) !== null;
    }

    /** How many erasures have waited longer than LATE_AFTER_SECONDS: worth a look. */
    public function late(): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM mail_store_erasures WHERE done_at IS NULL AND requested_at < ?', [$this->db->format($this->clock->now()->modify('-' . self::LATE_AFTER_SECONDS . ' seconds'))]);
    }

    /**
     * Every store id erased or being erased, for a restore of the whole server (bin/mailkern mail:erased-store-ids):
     * the tenant's store id, and the mailbox's, null for a whole tenant.
     *
     * @return list<array{tenant_store_id: string, mailbox_store_id: ?string}>
     */
    public function erasedStoreIds(): array
    {
        return array_map(static fn (array $r): array => [
            'tenant_store_id' => (string) $r['tenant_store_id'],
            'mailbox_store_id' => $r['mailbox_store_id'] === null ? null : (string) $r['mailbox_store_id'],
        ], $this->db->rows('SELECT tenant_store_id, mailbox_store_id FROM mail_store_erasures ORDER BY id'));
    }

    private static function storeId(mixed $id): bool
    {
        return is_string($id) && preg_match(self::STORE_ID, $id) === 1;
    }
}
