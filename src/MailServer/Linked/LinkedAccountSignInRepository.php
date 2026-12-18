<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Db\Connection;

/**
 * The rows of linked_account_sign_ins (work item #1036): a sign-in at Google that has started, kept until Google
 * sends the person back (LinkedAccountOAuth). A row is found by the hash of its state, never by the state itself.
 * Its sealed values (the PKCE verifier and the client secret) are read by LinkedAccountOAuth alone.
 */
final class LinkedAccountSignInRepository
{
    public const string PENDING = 'pending';
    /** Google has sent the person back and the sign-in is being finished: it is not taken a second time. */
    public const string WORKING = 'working';
    public const string LINKED = 'linked';
    public const string FAILED = 'failed';

    private const string COLUMNS = 's.id, s.public_id, s.tenant_id, t.public_id AS tenant_public_id, s.mailbox_id,'
        . ' m.public_id AS mailbox_public_id, m.address AS mailbox_address, s.linked_account_id, s.address, s.display_name,'
        . ' s.history_months, s.calendar, s.client_id, s.secret_sealed, s.verifier_sealed, s.outcome, s.outcome_reason,'
        . ' s.linked_account_public_id, s.expires_at, s.created_at, s.ended_at'
        . ' FROM linked_account_sign_ins s JOIN mailboxes m ON m.id = s.mailbox_id JOIN tenants t ON t.id = s.tenant_id';

    public function __construct(private readonly Connection $db)
    {
    }

    /** @param array<string, mixed> $row */
    public function insert(array $row): int
    {
        return $this->db->insert('linked_account_sign_ins', $row);
    }

    /**
     * The sign-in with this state's hash, its row locked for the rest of the transaction.
     *
     * @return array<string, mixed>|null
     */
    public function lockByState(string $stateHash): ?array
    {
        $this->db->row('SELECT id FROM linked_account_sign_ins WHERE state_hash = ? FOR UPDATE', [$stateHash]);
        return $this->db->row('SELECT ' . self::COLUMNS . ' WHERE s.state_hash = ?', [$stateHash]);
    }

    /** @return array<string, mixed>|null one sign-in of the mailbox, by its public id */
    public function find(int $mailboxId, string $publicId): ?array
    {
        return $this->db->row('SELECT ' . self::COLUMNS . ' WHERE s.mailbox_id = ? AND s.public_id = ?', [$mailboxId, $publicId]);
    }

    /** How many of the mailbox's sign-ins are still open (pending and not past their time). */
    public function openFor(int $mailboxId, string $now): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM linked_account_sign_ins WHERE mailbox_id = ? AND outcome IN (?, ?) AND expires_at > ?', [$mailboxId, self::PENDING, self::WORKING, $now]);
    }

    public function markWorking(int $id): void
    {
        $this->db->execute('UPDATE linked_account_sign_ins SET outcome = ? WHERE id = ?', [self::WORKING, $id]);
    }

    /**
     * The sign-in has ended: its sealed verifier and secret are no longer needed, so they are blanked at once (the
     * columns are NOT NULL; an empty value opens nowhere).
     */
    public function end(int $id, string $outcome, ?string $reason, ?string $linkedAccountPublicId, string $now): void
    {
        $this->db->execute(
            "UPDATE linked_account_sign_ins SET outcome = ?, outcome_reason = ?, linked_account_public_id = ?, ended_at = ?, verifier_sealed = '', secret_sealed = '' WHERE id = ?",
            [$outcome, $reason, $linkedAccountPublicId, $now, $id],
        );
    }

    /** Sign-ins whose time is up and that never came back end as expired. */
    public function expire(string $now): void
    {
        $this->db->execute(
            "UPDATE linked_account_sign_ins SET outcome = ?, outcome_reason = 'expired', ended_at = ?, verifier_sealed = '', secret_sealed = '' WHERE outcome IN (?, ?) AND expires_at <= ?",
            [self::FAILED, $now, self::PENDING, self::WORKING, $now],
        );
    }

    /** Ended sign-ins are removed an hour after they ended: LinkedAccount/signInStatus can tell them until then. */
    public function purge(string $before): void
    {
        $this->db->execute('DELETE FROM linked_account_sign_ins WHERE ended_at IS NOT NULL AND ended_at < ?', [$before]);
    }
}
