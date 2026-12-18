-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0048_mailbox_import_archive.sql (work item #1117). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #1117: an image that has 0048 applies
-- it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- What goes: which imports asked for the Online Archive, and the archive's count in their report. An import under way
-- that asked for it goes on with the main mailbox only (the older image does not ask for the archive); the archive's
-- mail it brought stays in the mailbox, counted in messages_imported. Nothing changes at Microsoft.
ALTER TABLE mailbox_imports DROP COLUMN IF EXISTS archive_messages_imported;
ALTER TABLE mailbox_imports DROP COLUMN IF EXISTS include_archive;
DELETE FROM schema_migrations WHERE name = '0048_mailbox_import_archive';
