-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1548, slice S1 of the plan "Mailkern: mail server change feed" (decision C3, the owner's go of
-- 2026-12-19): what changed for the mail server, so mk-mail drops its cached answers within one poll of
-- GET /internal/v1/changes instead of living out their TTLs (docs/MAILSERVER.md, section 1).
--
-- A row says only *what* changed, never *to what*: a kind, the tenant's mail store id, the mailbox's store id (NULL
-- for a tenant or domain change), the domain (only for domain.changed and dkim.changed) and the address (only for
-- mailbox.created and alias.added, so mk-mail can drop a cached "unknown" answer for it). No password, hash, name or
-- policy value. It is written in the same transaction as the change (MailServer\MailChanges::record), so a change
-- and its row commit together. id is the feed's cursor. Rows older than 24 hours are pruned every hour
-- (mail_changes.prune), the newest row always stays so the cursor's head survives.
--
-- A system table (no tenant_id): mk-mail reads it for every tenant at once, by mail store id, and the rows outlive
-- nothing they name by more than a day.
--
-- Additive only. Undo: database/rollbacks/0058_mail_changes.sql.
CREATE TABLE IF NOT EXISTS mail_changes (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    kind VARCHAR(32) CHARACTER SET ascii NOT NULL,
    tenant_store_id CHAR(36) CHARACTER SET ascii NOT NULL,
    mailbox_store_id CHAR(36) CHARACTER SET ascii NULL,
    domain VARCHAR(253) CHARACTER SET ascii NULL,
    address VARCHAR(254) NULL,
    created_at DATETIME(3) NOT NULL,
    PRIMARY KEY (id),
    KEY ix_mail_changes_created_at (created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
