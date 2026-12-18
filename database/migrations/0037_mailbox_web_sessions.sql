-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #687: a mailbox owner's browser sign-in for the web client (docs/MAILSERVER.md section 7, "Browser
-- sign-in"). mk-mail asks the control plane to sign a mailbox in with its own password (never an app password), and
-- keeps the session token the answer gives in an HttpOnly cookie on the mail host. Only the SHA-256 of the token is
-- stored here, so this table cannot sign anyone in. A session ends at expires_at, after 12 hours without use
-- (last_seen_at), at sign-out, when the mailbox's password changes, or with the mailbox (ON DELETE CASCADE).
-- Undo: database/rollbacks/0037_mailbox_web_sessions.sql (drops the table and this migration's record). No other
-- table changes.
CREATE TABLE IF NOT EXISTS mailbox_web_sessions (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    mailbox_id BIGINT UNSIGNED NOT NULL,
    token_hash CHAR(64) NOT NULL,
    created_at DATETIME(3) NOT NULL,
    last_seen_at DATETIME(3) NOT NULL,
    expires_at DATETIME(3) NOT NULL,
    UNIQUE KEY uq_mailbox_web_sessions_public_id (public_id),
    UNIQUE KEY uq_mailbox_web_sessions_token (token_hash),
    KEY idx_mailbox_web_sessions_mailbox (mailbox_id, id),
    KEY idx_mailbox_web_sessions_expires (expires_at),
    CONSTRAINT fk_mailbox_web_sessions_mailbox FOREIGN KEY (mailbox_id) REFERENCES mailboxes (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
