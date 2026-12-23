<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

use Mailkern\Db\Connection;
use Mailkern\Db\Page;

/**
 * The rows of mailbox_imports (M8.5). Reads never select the sealed columns, only whether a token is held; the sealed
 * values are written and read by MailboxImportService alone, through sealed() and the set arrays it passes.
 */
final class MailboxImportRepository
{
    private const string COLUMNS = 'i.id, i.public_id, i.tenant_id, i.mailbox_id, m.public_id AS mailbox_public_id, i.source, i.state, i.state_reason,'
        . ' i.sign_in_user_code, i.sign_in_uri, i.sign_in_expires_at, i.source_account, i.source_mailbox, (i.refresh_token_sealed IS NOT NULL) AS token_held,'
        . ' i.folders_total, i.folders_done, i.messages_imported, i.bytes_imported, i.errors, i.last_error, i.include_archive, i.archive_messages_imported, i.brings, i.kind_counts,'
        . ' i.version, i.created_at, i.created_by_label, i.updated_at, i.signed_in_at, i.ended_at'
        . ' FROM mailbox_imports i JOIN mailboxes m ON m.id = i.mailbox_id';

    /** What ending an import sets: the end, and both secrets gone. */
    public const array WIPE = ['sign_in_handle_sealed' => null, 'refresh_token_sealed' => null, 'token_sealed_at' => null, 'sign_in_user_code' => null, 'sign_in_uri' => null];

    public function __construct(private readonly Connection $db)
    {
    }

    /** @param array<string, mixed> $row */
    public function insert(array $row): int
    {
        return $this->db->insert('mailbox_imports', $row);
    }

    public function find(int $mailboxId, string $publicId): ?MailboxImport
    {
        $row = $this->db->row('SELECT ' . self::COLUMNS . ' WHERE i.mailbox_id = ? AND i.public_id = ?', [$mailboxId, $publicId]);
        return $row === null ? null : MailboxImport::fromRow($row);
    }

    /** An import by its public id alone, for the mail server's internal calls. */
    public function findByPublicId(string $publicId): ?MailboxImport
    {
        $row = $this->db->row('SELECT ' . self::COLUMNS . ' WHERE i.public_id = ?', [$publicId]);
        return $row === null ? null : MailboxImport::fromRow($row);
    }

    /** The import, its row locked for the rest of the transaction. */
    public function lock(int $id): ?MailboxImport
    {
        $this->db->row('SELECT id FROM mailbox_imports WHERE id = ? FOR UPDATE', [$id]);
        $row = $this->db->row('SELECT ' . self::COLUMNS . ' WHERE i.id = ?', [$id]);
        return $row === null ? null : MailboxImport::fromRow($row);
    }

    /**
     * The mailbox's imports, newest first.
     *
     * @return Page<MailboxImport>
     */
    public function list(int $mailboxId, int $limit, ?string $cursor): Page
    {
        $params = [$mailboxId];
        $where = 'i.mailbox_id = ?';
        if ($cursor !== null) {
            $where .= ' AND i.public_id < ?';
            $params[] = $cursor;
        }
        $rows = $this->db->rows('SELECT ' . self::COLUMNS . " WHERE $where ORDER BY i.public_id DESC LIMIT " . ($limit + 1), $params);
        $next = null;
        if (count($rows) > $limit) {
            array_pop($rows);
            $next = (string) $rows[count($rows) - 1]['public_id'];
        }
        return new Page(array_map(static fn (array $r): MailboxImport => MailboxImport::fromRow($r), $rows), $next);
    }

    /** The mailbox's import that has not ended, if it has one. */
    public function live(int $mailboxId): ?MailboxImport
    {
        $row = $this->db->row(
            'SELECT ' . self::COLUMNS . ' WHERE i.mailbox_id = ? AND i.state IN (' . self::placeholders(MailboxImport::LIVE) . ') ORDER BY i.id DESC LIMIT 1',
            array_merge([$mailboxId], MailboxImport::LIVE),
        );
        return $row === null ? null : MailboxImport::fromRow($row);
    }

    /**
     * The imports waiting for their sign-in, oldest first, with the sealed handle, the app it was started with (null
     * for the mail server's own), and whether it asked for the Online Archive (#1117), the contacts (#1147), the
     * calendars and the notes (#1697), and the shared mailbox it reads (#1855), null for the person's own.
     *
     * @return list<array{id: int, public_id: string, sign_in_expires_at: ?string, sealed: ?string, app: ?Microsoft365App, archive: bool, contacts: bool, calendar: bool, notes: bool, mailbox: ?string}>
     */
    public function waitingForSignIn(int $limit): array
    {
        return array_map(static fn (array $r): array => [
            'id' => (int) $r['id'],
            'public_id' => (string) $r['public_id'],
            'sign_in_expires_at' => $r['sign_in_expires_at'] === null ? null : (string) $r['sign_in_expires_at'],
            'sealed' => $r['sign_in_handle_sealed'] === null ? null : (string) $r['sign_in_handle_sealed'],
            'app' => Microsoft365App::fromColumns($r['m365_client_id'], $r['m365_tenant']),
            'archive' => (bool) $r['include_archive'],
            'contacts' => in_array(ImportKinds::CONTACTS, ImportKinds::fromColumn($r['brings']), true),
            'calendar' => in_array(ImportKinds::CALENDAR, ImportKinds::fromColumn($r['brings']), true),
            'notes' => in_array(ImportKinds::NOTES, ImportKinds::fromColumn($r['brings']), true),
            'mailbox' => $r['source_mailbox'] === null ? null : (string) $r['source_mailbox'],
        ], $this->db->rows(
            'SELECT id, public_id, sign_in_expires_at, sign_in_handle_sealed, m365_client_id, m365_tenant, include_archive, brings, source_mailbox FROM mailbox_imports WHERE state = ? ORDER BY id LIMIT ' . max(1, $limit),
            [MailboxImport::WAITING_FOR_SIGN_IN],
        ));
    }

    /**
     * The imports the mail server's engine is to run (M8.5 slice I3): queued, or running (picked up again after mk-mail
     * restarts), holding a refresh token, in a mailbox and tenant that are not deleted and have their store ids; oldest
     * first. No sealed value. app is the one the import signed in with (#1095), left out for the mail server's own.
     * brings is there only for an import from Microsoft 365 that brings more than the mail: its kinds (#1147 S4, such as
     * ["mail", "contacts", "calendar"]), and "archive" for one that asked for the Online Archive (#1117). An import of the mail
     * alone is queued as it was, without it. shared_mailbox is there only for an import that reads one (#1855): its address.
     *
     * @return list<array{id: string, source: string, tenant_store_id: string, mailbox_store_id: string, account: ?string, app?: array{client_id: string, tenant: ?string}, brings?: list<string>, shared_mailbox?: string}>
     */
    public function runnable(int $limit): array
    {
        $rows = $this->db->rows(
            'SELECT i.public_id, i.source, t.mail_store_id, m.store_id, i.source_account, i.m365_client_id, i.m365_tenant, i.include_archive, i.brings, i.source_mailbox FROM mailbox_imports i'
            . ' JOIN mailboxes m ON m.id = i.mailbox_id JOIN tenants t ON t.id = i.tenant_id'
            . ' WHERE i.state IN (?, ?) AND i.refresh_token_sealed IS NOT NULL AND m.deleted_at IS NULL AND t.deleted_at IS NULL'
            . ' AND t.mail_store_id IS NOT NULL AND m.store_id IS NOT NULL ORDER BY i.id LIMIT ' . max(1, $limit),
            [MailboxImport::QUEUED, MailboxImport::RUNNING],
        );
        return array_map(static function (array $r): array {
            $app = Microsoft365App::fromColumns($r['m365_client_id'], $r['m365_tenant']);
            $brings = $r['source'] === MailImportSources::MICROSOFT_365
                ? [...ImportKinds::fromColumn($r['brings']), ...((bool) $r['include_archive'] ? ['archive'] : [])]
                : [ImportKinds::MAIL];
            return [
                'id' => (string) $r['public_id'],
                'source' => (string) $r['source'],
                'tenant_store_id' => (string) $r['mail_store_id'],
                'mailbox_store_id' => (string) $r['store_id'],
                'account' => $r['source_account'] === null ? null : (string) $r['source_account'],
            ] + ($app === null ? [] : ['app' => $app->toArray()])
                + ($brings === [ImportKinds::MAIL] ? [] : ['brings' => $brings])
                + ($r['source_mailbox'] === null ? [] : ['shared_mailbox' => (string) $r['source_mailbox']]);
        }, $rows);
    }

    /** One sealed column of the import: sign_in_handle_sealed or refresh_token_sealed. */
    public function sealed(int $id, string $column): ?string
    {
        if (!in_array($column, ['sign_in_handle_sealed', 'refresh_token_sealed'], true)) {
            throw new \InvalidArgumentException("$column is not a sealed column.");
        }
        $value = $this->db->value("SELECT $column FROM mailbox_imports WHERE id = ?", [$id]);
        return is_string($value) ? $value : null;
    }

    /**
     * Change columns when the stored version is still $version; returns false when it moved on.
     *
     * @param array<string, mixed> $set
     */
    public function update(int $id, int $version, array $set): bool
    {
        $set['version'] = $version + 1;
        $set['updated_at'] = $this->db->now();
        return $this->db->update('mailbox_imports', $set, ['id' => $id, 'version' => $version]) === 1;
    }

    /**
     * End every import of the mailbox that has not ended, as cancelled with $reason, both secrets gone (the mailbox is
     * deleted). Returns the public ids that ended.
     *
     * @return list<string>
     */
    public function cancelLive(int $mailboxId, string $reason): array
    {
        $ids = array_map('strval', $this->db->column(
            'SELECT public_id FROM mailbox_imports WHERE mailbox_id = ? AND state IN (' . self::placeholders(MailboxImport::LIVE) . ') FOR UPDATE',
            array_merge([$mailboxId], MailboxImport::LIVE),
        ));
        if ($ids === []) {
            return [];
        }
        $now = $this->db->now();
        $this->db->execute(
            'UPDATE mailbox_imports SET state = ?, state_reason = ?, ended_at = ?, updated_at = ?, version = version + 1,'
            . ' sign_in_handle_sealed = NULL, refresh_token_sealed = NULL, token_sealed_at = NULL, sign_in_user_code = NULL, sign_in_uri = NULL'
            . ' WHERE mailbox_id = ? AND state IN (' . self::placeholders(MailboxImport::LIVE) . ')',
            array_merge([MailboxImport::CANCELLED, $reason, $now, $now, $mailboxId], MailboxImport::LIVE),
        );
        return $ids;
    }

    /** How many imports the mailbox has, for the preview of erasing it. */
    public function countFor(int $mailboxId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM mailbox_imports WHERE mailbox_id = ?', [$mailboxId]);
    }

    /** @param list<string> $values */
    private static function placeholders(array $values): string
    {
        return implode(',', array_fill(0, count($values), '?'));
    }
}
