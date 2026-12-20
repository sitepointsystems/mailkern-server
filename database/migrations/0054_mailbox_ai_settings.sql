-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1467, slice S3 of the plan "Mailkern: AI assist in the mail clients" (#1433): a mailbox user's own AI
-- assist setting, kept on the server so it holds on every device and over every door (decision 11).
--
-- mailbox_ai_settings has one row per mailbox whose user ever changed it, gone with the mailbox. No row means the
-- defaults: on (the tenant's key is the opt-in), the statement not yet seen, no language. tenant_id is the mailbox's
-- tenant, so the row is the tenant's like every other.
-- - enabled is the user's off switch: 0 means no AI for this mailbox over any door, whatever the tenant has set.
-- - notice_seen_at is when the user read the plain statement of what is sent where and chose "Continue". Until then no
--   call is sent (noticeRequired, decision 12).
-- - language is the target language of Translate the user last chose, a BCP 47 tag, or null for the browser's.
-- - updated_at is the last change, which the mailbox's page shows beside the switch.
-- No text, no address and no message is kept here.
--
-- Additive only. Undo: database/rollbacks/0054_mailbox_ai_settings.sql.
CREATE TABLE IF NOT EXISTS mailbox_ai_settings (
    mailbox_id BIGINT UNSIGNED NOT NULL PRIMARY KEY,
    tenant_id BIGINT UNSIGNED NOT NULL,
    enabled TINYINT(1) NOT NULL DEFAULT 1,
    notice_seen_at DATETIME(3) NULL,
    language VARCHAR(35) CHARACTER SET ascii NULL,
    updated_at DATETIME(3) NOT NULL,
    KEY idx_mailbox_ai_settings_tenant (tenant_id),
    CONSTRAINT fk_mailbox_ai_settings_mailbox FOREIGN KEY (mailbox_id) REFERENCES mailboxes (id) ON DELETE CASCADE,
    CONSTRAINT fk_mailbox_ai_settings_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
