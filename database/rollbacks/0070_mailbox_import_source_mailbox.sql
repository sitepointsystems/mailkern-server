-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0070_mailbox_import_source_mailbox.sql (work item #1855). The migrator only goes forward, so
-- this file is run by hand, and only together with going back to an image from before it: an image that has 0070
-- applies it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Cancel every import of a shared mailbox that has not ended first (SELECT public_id FROM mailbox_imports WHERE
-- source_mailbox IS NOT NULL AND ended_at IS NULL): without the column it would go on as an import of the own mailbox of
-- the person who signed in, into the same mailbox.
--
-- What goes: which imports read a shared mailbox. The mail they brought stays. Nothing changes at Microsoft.
ALTER TABLE mailbox_imports DROP COLUMN IF EXISTS source_mailbox;
DELETE FROM schema_migrations WHERE name = '0070_mailbox_import_source_mailbox';
