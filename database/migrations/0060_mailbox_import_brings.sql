-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1147 slice S4 (docs/MAILSERVER.md section 7, M8.5): a Microsoft 365 import brings more than the mail:
-- the contacts now, the calendar and the notes in their own slices. The owner's yes to this migration and its two
-- columns: question 2362, 2026-12-20.
--
-- brings is what the person who started the import ticked, the kinds in a fixed order, comma-separated ("mail",
-- "mail,contacts"); NULL is the mail only, which every import from before this migration is. Its sign-in asked the
-- permissions of these kinds and no others, and the refresh of its token asks exactly those: a refresh that asks a
-- permission the sign-in did not is refused by Microsoft, so an import keeps the kinds it was signed in with.
--
-- kind_counts is the report per kind besides the mail, as the mail server reports it:
-- {"contacts": {"imported": n, "left_out": n}}. NULL until a report has one.
--
-- Additive only. Undo: database/rollbacks/0060_mailbox_import_brings.sql.
ALTER TABLE mailbox_imports ADD COLUMN IF NOT EXISTS brings VARCHAR(64) NULL AFTER include_archive;
ALTER TABLE mailbox_imports ADD COLUMN IF NOT EXISTS kind_counts JSON NULL AFTER archive_messages_imported;
