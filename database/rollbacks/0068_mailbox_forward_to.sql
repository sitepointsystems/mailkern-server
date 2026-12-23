-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0068_mailbox_forward_to.sql (work item #1754). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #1754: an image that has 0068
-- applies it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Every mailbox's outside address and the list of allowed domains go, and applying 0068 again starts with none: nothing
-- is forwarded until a domain is added and each address is entered again. The audit log still names them. Mail already
-- delivered or forwarded stays as it is.
DROP TABLE IF EXISTS mail_forward_domains;
ALTER TABLE mailboxes DROP COLUMN IF EXISTS forward_to;
DELETE FROM schema_migrations WHERE name = '0068_mailbox_forward_to';
