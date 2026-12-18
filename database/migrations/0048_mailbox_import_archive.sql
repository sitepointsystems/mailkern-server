-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1117 (docs/MAILSERVER.md section 7, M8.5, the Online Archive's slice G2): a Microsoft 365 import can read
-- the source's Online Archive too, a Microsoft preview, when the person who starts it ticks "Include the Online Archive
-- (Microsoft preview)". The owner's yes to this migration: question 1792, 2026-12-18.
--
-- include_archive is that box: 1 for an import that asked for the archive, so its sign-in asks User.Read.All as well
-- and every run reads the archive. archive_messages_imported is how many of messages_imported came from the archive,
-- as the mail server reports it, for the report that shows the archive's messages apart.
--
-- Additive only: every import from before this migration gets 0 and 0, an import of the main mailbox alone, as it was.
-- Undo: database/rollbacks/0048_mailbox_import_archive.sql.
ALTER TABLE mailbox_imports ADD COLUMN IF NOT EXISTS include_archive TINYINT(1) NOT NULL DEFAULT 0 AFTER m365_tenant;
ALTER TABLE mailbox_imports ADD COLUMN IF NOT EXISTS archive_messages_imported BIGINT UNSIGNED NOT NULL DEFAULT 0 AFTER messages_imported;
