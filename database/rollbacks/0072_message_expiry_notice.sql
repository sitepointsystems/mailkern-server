-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0072_message_expiry_notice.sql (work item #1779). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before it: an image that has 0072 applies it
-- again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- What goes: which messages are expiry notices. The messages stay. A suspended tenant's notice that is still queued is
-- then held as the tenant's other mail is, and goes out when the suspension ends.
ALTER TABLE messages DROP COLUMN IF EXISTS expiry_notice;
DELETE FROM schema_migrations WHERE name = '0072_message_expiry_notice';
