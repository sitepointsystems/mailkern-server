-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0064_drop_password_tokens.sql (work item #1552): password_tokens again, as
-- 0005_password_tokens made it, and empty: the dropped rows were expired links and are not brought back. The migrator
-- only goes forward, so this file is run by hand, and only together with going back to an image from before #1552:
-- an image that has 0064 applies it again at its next start. Run it with the mariadb client against the Mailkern
-- database.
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
DELETE FROM schema_migrations WHERE name = '0064_drop_password_tokens';
