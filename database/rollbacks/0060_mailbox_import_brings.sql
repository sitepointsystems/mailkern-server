-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0060_mailbox_import_brings.sql (work item #1147 S4). The migrator only goes forward, so
-- this file is run by hand, and only together with going back to an image from before it: an image that has 0060
-- applies it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- What goes: which imports asked for their contacts, and the contacts' counts in their report. An import under way
-- that asked for them goes on with the mail only (the older image does not ask Contacts.Read, which its refresh token
-- still holds); the contacts it brought stay in the address books. Nothing changes at Microsoft.
ALTER TABLE mailbox_imports DROP COLUMN IF EXISTS kind_counts;
ALTER TABLE mailbox_imports DROP COLUMN IF EXISTS brings;
DELETE FROM schema_migrations WHERE name = '0060_mailbox_import_brings';
