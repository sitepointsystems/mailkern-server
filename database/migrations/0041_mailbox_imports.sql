-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #470 (M8.5 slice I1, docs/MAILSERVER.md section 7): imports of mail from another provider into a
-- mailbox, for the move off Microsoft 365. One row per import of one mailbox (a mailbox of kind 'user'); at most one
-- that has not ended per mailbox (the service checks it under the mailbox's row lock).
--
-- state: waiting_for_sign_in (the person who owns the source mailbox is shown sign_in_user_code), queued (signed in,
-- waiting for the mail server's import engine), running, paused, and the ends finished, cancelled, failed.
-- state_reason says why it is paused or ended, as a short code (by_person, quota_full, sign_in_expired, ...).
--
-- The two secrets are sealed (Shared\Crypto\Encryptor, the import's public id and the secret's purpose sealed in,
-- so a value copied onto another row does not open there) and never shown, logged or put in the audit:
-- sign_in_handle_sealed is the source's handle on the sign-in under way (Microsoft's device code), refresh_token_sealed
-- the refresh token the sign-in gave. Both are set to NULL when the import ends, and when its mailbox is deleted.
-- The progress counters are written by the import engine (slice I2); they start at 0.
-- Undo: database/rollbacks/0041_mailbox_imports.sql.
CREATE TABLE IF NOT EXISTS mailbox_imports (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    mailbox_id BIGINT UNSIGNED NOT NULL,
    source VARCHAR(32) NOT NULL,
    state VARCHAR(24) NOT NULL,
    state_reason VARCHAR(64) NULL,
    sign_in_user_code VARCHAR(32) NULL,
    sign_in_uri VARCHAR(255) NULL,
    sign_in_expires_at DATETIME(3) NULL,
    sign_in_handle_sealed TEXT NULL,
    source_account VARCHAR(254) NULL,
    refresh_token_sealed TEXT NULL,
    token_sealed_at DATETIME(3) NULL,
    folders_total INT UNSIGNED NOT NULL DEFAULT 0,
    folders_done INT UNSIGNED NOT NULL DEFAULT 0,
    messages_imported BIGINT UNSIGNED NOT NULL DEFAULT 0,
    bytes_imported BIGINT UNSIGNED NOT NULL DEFAULT 0,
    errors INT UNSIGNED NOT NULL DEFAULT 0,
    last_error VARCHAR(255) NULL,
    version INT UNSIGNED NOT NULL DEFAULT 1,
    created_at DATETIME(3) NOT NULL,
    created_by_label VARCHAR(254) NOT NULL,
    updated_at DATETIME(3) NOT NULL,
    signed_in_at DATETIME(3) NULL,
    ended_at DATETIME(3) NULL,
    UNIQUE KEY uq_mailbox_imports_public_id (public_id),
    KEY ix_mailbox_imports_mailbox (mailbox_id, state),
    KEY ix_mailbox_imports_state (state),
    KEY ix_mailbox_imports_tenant (tenant_id),
    CONSTRAINT fk_mailbox_imports_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_mailbox_imports_mailbox FOREIGN KEY (mailbox_id) REFERENCES mailboxes (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
