-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1036 (slice L6 of the live linked accounts, docs/LINKED-ACCOUNTS-GOOGLE.md): a linked Gmail account
-- that signs in with Google OAuth, through an OAuth client the person made in their own Google Cloud project.
--
-- On linked_accounts, for an account whose auth is 'oauth':
--   - password_sealed holds the refresh token, sealed for the purpose refresh_token (a password does not open as one,
--     nor one as a password). So credentials_held, and dropping it when the mailbox is deleted, work as before.
--   - oauth_client_id is the person's OAuth client id. It is not a secret: Google shows it on its sign-in page.
--   - oauth_secret_sealed is that client's secret, sealed (the account's id and the purpose sealed in).
--   - oauth_access_sealed and oauth_access_expires_at are the last access token, sealed, and when Google said it ends.
--     It is used for at most that long, and fetched again with the refresh token after that.
--   - Every sealed value is in no answer, log or audit entry, and goes when the mailbox is deleted.
--
-- linked_account_sign_ins is one sign-in at Google that has started and not yet come back. It is made by the
-- mailbox's own person (LinkedAccount/signIn) and is used once, by Google's redirect to /oauth/google/callback:
--   - state_hash is the SHA-256 of the state sent to Google (the state itself is in no row).
--   - verifier_sealed is the PKCE code verifier, sealed.
--   - linked_account_id is set when an account signs in again. Otherwise address, display_name and history_months
--     are the account to be made, and client_id and secret_sealed are the client to use.
--   - outcome is pending, linked or failed (with outcome_reason). linked_account_public_id is the account made or
--     signed in again, for LinkedAccount/signInStatus.
--   - A row is good for 10 minutes and is removed an hour after it ends.
--
-- Undo: database/rollbacks/0043_linked_account_oauth.sql.
ALTER TABLE linked_accounts ADD COLUMN IF NOT EXISTS oauth_client_id VARCHAR(256) NULL AFTER password_sealed_at;
ALTER TABLE linked_accounts ADD COLUMN IF NOT EXISTS oauth_secret_sealed TEXT NULL AFTER oauth_client_id;
ALTER TABLE linked_accounts ADD COLUMN IF NOT EXISTS oauth_access_sealed TEXT NULL AFTER oauth_secret_sealed;
ALTER TABLE linked_accounts ADD COLUMN IF NOT EXISTS oauth_access_expires_at DATETIME(3) NULL AFTER oauth_access_sealed;

CREATE TABLE IF NOT EXISTS linked_account_sign_ins (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    mailbox_id BIGINT UNSIGNED NOT NULL,
    state_hash CHAR(64) NOT NULL,
    verifier_sealed TEXT NOT NULL,
    linked_account_id BIGINT UNSIGNED NULL,
    address VARCHAR(254) NOT NULL,
    display_name VARCHAR(256) NULL,
    history_months SMALLINT UNSIGNED NULL,
    client_id VARCHAR(256) NOT NULL,
    secret_sealed TEXT NOT NULL,
    outcome VARCHAR(16) NOT NULL,
    outcome_reason VARCHAR(64) NULL,
    linked_account_public_id VARCHAR(40) NULL,
    expires_at DATETIME(3) NOT NULL,
    created_at DATETIME(3) NOT NULL,
    ended_at DATETIME(3) NULL,
    UNIQUE KEY uq_linked_account_sign_ins_public_id (public_id),
    UNIQUE KEY uq_linked_account_sign_ins_state (state_hash),
    KEY ix_linked_account_sign_ins_mailbox (mailbox_id),
    KEY ix_linked_account_sign_ins_expires (expires_at),
    CONSTRAINT fk_linked_account_sign_ins_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_linked_account_sign_ins_mailbox FOREIGN KEY (mailbox_id) REFERENCES mailboxes (id) ON DELETE CASCADE,
    CONSTRAINT fk_linked_account_sign_ins_account FOREIGN KEY (linked_account_id) REFERENCES linked_accounts (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
