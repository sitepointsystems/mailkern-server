-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1031 (slice L1 of the live linked accounts, docs/MAILSERVER.md section 7): another provider's mailbox
-- (Gmail, or any IMAP and SMTP server) that a mailbox of kind 'user' reads and answers from. One row per linked
-- account of a mailbox, at most 10 a mailbox (the service checks it under the mailbox's row lock), one per address.
--
-- address is the linked mailbox's own address, and with display_name the Identity mail is sent as. preset names the
-- provider whose servers it uses (gmail, icloud, fastmail), NULL for servers typed by hand; the servers are kept
-- either way. Both are reached over TLS only: imap on implicit TLS, smtp_security tls (implicit) or starttls.
-- username is the login of both servers. auth is how it logs in: 'password' (an app password, where the provider has
-- them); Google OAuth with the user's own app is slice L6.
--
-- password_sealed is the password, sealed (Shared\Crypto\Encryptor, the account's public id and the purpose sealed
-- in, so a value copied onto another row does not open there), never shown, logged or put in the audit. It is set to
-- NULL when the mailbox is deleted (the account is then paused, reason mailbox_deleted, and takes a new password).
--
-- store_id is the mail store the account's copy of the mail is kept in, its own JMAP account (slice L2 fills it).
-- history_months is how far back the first pull goes (NULL: all of it). state is active or paused, with
-- state_reason (by_person, mailbox_deleted). last_check_* is the last connection test of the saved account: ok,
-- unreachable, or the refusal's reason (sign_in_refused, certificate_refused, tls_unavailable, address_refused).
-- Undo: database/rollbacks/0042_linked_accounts.sql.
CREATE TABLE IF NOT EXISTS linked_accounts (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    mailbox_id BIGINT UNSIGNED NOT NULL,
    store_id CHAR(36) NOT NULL,
    address VARCHAR(254) NOT NULL,
    display_name VARCHAR(256) NULL,
    preset VARCHAR(16) NULL,
    username VARCHAR(254) NOT NULL,
    imap_host VARCHAR(253) NOT NULL,
    imap_port SMALLINT UNSIGNED NOT NULL,
    smtp_host VARCHAR(253) NOT NULL,
    smtp_port SMALLINT UNSIGNED NOT NULL,
    smtp_security VARCHAR(8) NOT NULL,
    auth VARCHAR(16) NOT NULL DEFAULT 'password',
    password_sealed TEXT NULL,
    password_sealed_at DATETIME(3) NULL,
    history_months SMALLINT UNSIGNED NULL,
    state VARCHAR(16) NOT NULL,
    state_reason VARCHAR(64) NULL,
    last_checked_at DATETIME(3) NULL,
    last_check_imap VARCHAR(32) NULL,
    last_check_smtp VARCHAR(32) NULL,
    version INT UNSIGNED NOT NULL DEFAULT 1,
    created_at DATETIME(3) NOT NULL,
    created_by_label VARCHAR(254) NOT NULL,
    updated_at DATETIME(3) NOT NULL,
    UNIQUE KEY uq_linked_accounts_public_id (public_id),
    UNIQUE KEY uq_linked_accounts_store_id (store_id),
    UNIQUE KEY uq_linked_accounts_address (mailbox_id, address),
    KEY ix_linked_accounts_tenant (tenant_id),
    KEY ix_linked_accounts_state (state),
    CONSTRAINT fk_linked_accounts_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_linked_accounts_mailbox FOREIGN KEY (mailbox_id) REFERENCES mailboxes (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
