-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0049_litigation_hold_level.sql (work item #969). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #969: an image that has 0049 applies
-- it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- What goes: the level each hold was placed from. Every hold stays on; the older image lets anyone who may edit the
-- mailbox or tenant lift it, as before #969.
ALTER TABLE mailboxes DROP COLUMN IF EXISTS hold_by_level;
ALTER TABLE tenants DROP COLUMN IF EXISTS mail_hold_by_level;
DELETE FROM schema_migrations WHERE name = '0049_litigation_hold_level';
