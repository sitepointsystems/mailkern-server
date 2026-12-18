-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0039_shared_mailboxes.sql (work item #941). The migrator only goes forward, so this file
-- is run by hand, and only together with going back to an image from before #941: an image that has 0039 applies it
-- again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- An image from before #941 would take a shared mailbox for an ordinary one, so the shared mailboxes are erased here
-- (with their aliases, app passwords and other rows that cascade). Their messages stay in mk-mail's store under their
-- store ids, as any erased mailbox's do. Export what you need from them first.
DROP TABLE IF EXISTS mailbox_members;
DELETE FROM mailboxes WHERE kind = 'shared';
ALTER TABLE mailboxes DROP COLUMN IF EXISTS kind;
DELETE FROM schema_migrations WHERE name = '0039_shared_mailboxes';
