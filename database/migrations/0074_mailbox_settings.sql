-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #2235, the first server step of the plan "Mailkern: settings sync across the webmail and the apps" (#2233).
-- The owner's yes to this migration: the go on that plan, 2026-12-27.
--
-- mailbox_settings has one document per mailbox whose user ever saved one: the look and layout choices of the webmail
-- and the apps that follow the mailbox from device to device. No row means that nothing was saved yet.
-- - tenant_id is the mailbox's tenant, so the row is the tenant's like every other.
-- - version is 1 for the first document and one higher for each changed one, so a device can tell which it has.
-- - settings is a JSON object with known keys only (src/MailServer/MailboxSettingsRules.php): no password, no token, no
--   linked account. TEXT is the size limit too: at most 65,535 bytes.
-- - updated_at is the last change.
-- The row goes with its mailbox and its tenant (the foreign keys), and stays while a mailbox is only soft-deleted.
--
-- Additive only. Undo: database/rollbacks/0074_mailbox_settings.sql.
CREATE TABLE IF NOT EXISTS mailbox_settings (
    mailbox_id BIGINT UNSIGNED NOT NULL PRIMARY KEY,
    tenant_id BIGINT UNSIGNED NOT NULL,
    version INT UNSIGNED NOT NULL DEFAULT 1,
    settings TEXT NOT NULL,
    updated_at DATETIME(3) NOT NULL,
    KEY ix_mailbox_settings_tenant (tenant_id),
    CONSTRAINT fk_mailbox_settings_mailbox FOREIGN KEY (mailbox_id) REFERENCES mailboxes (id) ON DELETE CASCADE,
    CONSTRAINT fk_mailbox_settings_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
