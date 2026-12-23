<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Db\Connection;
use Mailkern\Db\Page;

/**
 * The rows of linked_accounts (work item #1031). Reads never select the sealed password, only whether one is held;
 * it is written and read by LinkedAccountService alone, through sealedPassword() and the set arrays it passes.
 */
final class LinkedAccountRepository
{
    private const string COLUMNS = 'l.id, l.public_id, l.tenant_id, l.mailbox_id, m.public_id AS mailbox_public_id, l.address, l.display_name,'
        . ' l.preset, l.username, l.imap_host, l.imap_port, l.smtp_host, l.smtp_port, l.smtp_security, l.auth,'
        . ' (l.password_sealed IS NOT NULL) AS credentials_held, l.history_months, l.state, l.state_reason,'
        . ' l.last_checked_at, l.last_check_imap, l.last_check_smtp, l.version, l.created_at, l.created_by_label, l.updated_at, l.store_id, l.oauth_client_id,'
        . ' l.oauth_scopes, l.calendar_enabled, l.calendar_state, l.calendar_state_reason'
        . ' FROM linked_accounts l JOIN mailboxes m ON m.id = l.mailbox_id';

    /** @param ?LinkedAccountServers $servers reads the servers of the accounts on this installation at each use (#1840); null where no server is used */
    public function __construct(private readonly Connection $db, private readonly ?LinkedAccountServers $servers = null)
    {
    }

    /**
     * @param list<array<string, mixed>> $rows
     * @return list<LinkedAccount>
     */
    private function records(array $rows): array
    {
        return array_map(LinkedAccount::fromRow(...), $this->servers?->current($rows) ?? $rows);
    }

    /** @param array<string, mixed> $row */
    public function insert(array $row): int
    {
        return $this->db->insert('linked_accounts', $row);
    }

    public function find(int $mailboxId, string $publicId): ?LinkedAccount
    {
        $row = $this->db->row('SELECT ' . self::COLUMNS . ' WHERE l.mailbox_id = ? AND l.public_id = ?', [$mailboxId, $publicId]);
        return $row === null ? null : $this->records([$row])[0];
    }

    /** The account by its public id, whatever its mailbox: for the mail server's pull (#1032). */
    public function findByPublicId(string $publicId): ?LinkedAccount
    {
        $row = $this->db->row('SELECT ' . self::COLUMNS . ' WHERE l.public_id = ?', [$publicId]);
        return $row === null ? null : $this->records([$row])[0];
    }

    /** The account, its row locked for the rest of the transaction. */
    public function lock(int $id): ?LinkedAccount
    {
        $this->db->row('SELECT id FROM linked_accounts WHERE id = ? FOR UPDATE', [$id]);
        $row = $this->db->row('SELECT ' . self::COLUMNS . ' WHERE l.id = ?', [$id]);
        return $row === null ? null : $this->records([$row])[0];
    }

    /**
     * The mailbox's linked accounts, oldest first.
     *
     * @return Page<LinkedAccount>
     */
    public function list(int $mailboxId, int $limit, ?string $cursor): Page
    {
        $params = [$mailboxId];
        $where = 'l.mailbox_id = ?';
        if ($cursor !== null) {
            $where .= ' AND l.public_id > ?';
            $params[] = $cursor;
        }
        $rows = $this->db->rows('SELECT ' . self::COLUMNS . " WHERE $where ORDER BY l.public_id LIMIT " . ($limit + 1), $params);
        $next = null;
        if (count($rows) > $limit) {
            array_pop($rows);
            $next = (string) $rows[count($rows) - 1]['public_id'];
        }
        return new Page($this->records($rows), $next);
    }

    public function countFor(int $mailboxId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM linked_accounts WHERE mailbox_id = ?', [$mailboxId]);
    }

    public function addressTaken(int $mailboxId, string $address): bool
    {
        return $this->db->value('SELECT id FROM linked_accounts WHERE mailbox_id = ? AND address = ?', [$mailboxId, $address]) !== null;
    }

    /** The sealed password, or for an OAuth account (#1036) the sealed refresh token. */
    public function sealedPassword(int $id): ?string
    {
        $value = $this->db->value('SELECT password_sealed FROM linked_accounts WHERE id = ?', [$id]);
        return is_string($value) ? $value : null;
    }

    /**
     * An OAuth account's other sealed values (#1036): its client secret, and the last access token with when it ends.
     *
     * @return array{secret: ?string, access: ?string, access_expires_at: ?string}
     */
    public function sealedOAuth(int $id): array
    {
        $row = $this->db->row('SELECT oauth_secret_sealed, oauth_access_sealed, oauth_access_expires_at FROM linked_accounts WHERE id = ?', [$id]) ?? [];
        $text = static fn (string $k): ?string => is_string($row[$k] ?? null) ? $row[$k] : null;
        return ['secret' => $text('oauth_secret_sealed'), 'access' => $text('oauth_access_sealed'), 'access_expires_at' => $text('oauth_access_expires_at')];
    }

    /** Keep a new access token (sealed) and when it ends, without a new version: it is not a change of the account. */
    public function keepAccessToken(int $id, string $sealed, string $expiresAt): void
    {
        $this->db->execute('UPDATE linked_accounts SET oauth_access_sealed = ?, oauth_access_expires_at = ? WHERE id = ?', [$sealed, $expiresAt, $id]);
    }

    /** The access token is not to be used again. */
    public function dropAccessToken(int $id): void
    {
        $this->db->execute('UPDATE linked_accounts SET oauth_access_sealed = NULL, oauth_access_expires_at = NULL WHERE id = ?', [$id]);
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
        return $this->db->update('linked_accounts', $set, ['id' => $id, 'version' => $version]) === 1;
    }

    /**
     * The store ids of a live mailbox and its tenant, as the mail server's list of linked accounts names them (null for
     * one it does not list: it has no copies).
     *
     * @return array{tenant: string, mailbox: string}|null
     */
    public function storeIds(int $mailboxId): ?array
    {
        $row = $this->db->row(
            'SELECT t.mail_store_id, m.store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id'
            . " WHERE m.id = ? AND m.deleted_at IS NULL AND t.deleted_at IS NULL AND m.kind = 'user' AND t.mail_store_id IS NOT NULL AND m.store_id IS NOT NULL",
            [$mailboxId],
        );
        return $row === null ? null : ['tenant' => (string) $row['mail_store_id'], 'mailbox' => (string) $row['store_id']];
    }

    public function delete(int $id): void
    {
        $this->db->execute('DELETE FROM linked_accounts WHERE id = ?', [$id]);
    }

    /**
     * The mailbox is deleted: every linked account of it is paused (mailbox_deleted), and its password goes at once.
     * For an OAuth account (#1036) that is the refresh token, and the client secret and the access token go with it.
     * Sign-ins at Google that have not come back go too. Returns the public ids that changed.
     *
     * @return list<string>
     */
    public function pauseForDeletedMailbox(int $mailboxId): array
    {
        $this->db->execute('DELETE FROM linked_account_sign_ins WHERE mailbox_id = ?', [$mailboxId]);
        $ids = array_map('strval', $this->db->column(
            'SELECT public_id FROM linked_accounts WHERE mailbox_id = ? AND (password_sealed IS NOT NULL OR oauth_secret_sealed IS NOT NULL OR oauth_access_sealed IS NOT NULL OR state <> ? OR state_reason IS NULL OR state_reason <> ?) FOR UPDATE',
            [$mailboxId, LinkedAccount::PAUSED, 'mailbox_deleted'],
        ));
        if ($ids === []) {
            return [];
        }
        $this->db->execute(
            'UPDATE linked_accounts SET state = ?, state_reason = ?, password_sealed = NULL, password_sealed_at = NULL, oauth_secret_sealed = NULL,'
            . ' oauth_access_sealed = NULL, oauth_access_expires_at = NULL, updated_at = ?, version = version + 1 WHERE mailbox_id = ?',
            [LinkedAccount::PAUSED, 'mailbox_deleted', $this->db->now(), $mailboxId],
        );
        return $ids;
    }
}
