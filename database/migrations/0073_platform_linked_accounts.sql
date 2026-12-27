-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #2240: how many linked accounts a mailbox may have is a setting of the platform operator, and there is no
-- limit until one is set. Before this it was 10, in the code.
--
-- platform_linked_accounts has one row, id 1, inserted here at version 0 (never saved). max_per_mailbox NULL is no limit.
--
-- Additive only. Undo: database/rollbacks/0073_platform_linked_accounts.sql.
CREATE TABLE IF NOT EXISTS platform_linked_accounts (
    id TINYINT UNSIGNED NOT NULL PRIMARY KEY,
    max_per_mailbox INT UNSIGNED NULL,
    version INT UNSIGNED NOT NULL DEFAULT 0,
    updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_by_label VARCHAR(254) NOT NULL DEFAULT '',
    CONSTRAINT chk_platform_linked_accounts_one_row CHECK (id = 1)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

INSERT IGNORE INTO platform_linked_accounts (id) VALUES (1);
