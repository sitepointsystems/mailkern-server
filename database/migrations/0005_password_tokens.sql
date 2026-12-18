-- Set-password links for accounts created by "Add member" (docs/PLAN.md, R1 and R2a). Such an account
-- starts with a password hash that can never match; its one link is a random token of which only the
-- HMAC is kept (key derived from APP_KEY). One row per user: a new link replaces the earlier one. A row
-- is deleted when its link is used, and the hourly prune job deletes expired rows. Erasing the user
-- erases the row. People belong to the platform, not to a tenant, so this table has no tenant_id.
CREATE TABLE IF NOT EXISTS password_tokens (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    user_id BIGINT UNSIGNED NOT NULL,
    token_hash CHAR(64) NOT NULL,
    created_at DATETIME(3) NOT NULL,
    expires_at DATETIME(3) NOT NULL,
    UNIQUE KEY uq_password_tokens_user (user_id),
    UNIQUE KEY uq_password_tokens_hash (token_hash),
    KEY ix_password_tokens_expires (expires_at),
    CONSTRAINT fk_password_tokens_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
