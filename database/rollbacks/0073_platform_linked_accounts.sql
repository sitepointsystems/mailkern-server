-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0073_platform_linked_accounts.sql (work item #2240). The migrator only goes forward, so
-- this file is run by hand, and only together with going back to an image from before #2240: an image that has 0073
-- applies it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- The platform's limit goes. The older image allows 10 linked accounts a mailbox: a mailbox with more keeps them all,
-- working, and cannot link another until it has fewer than 10.
DROP TABLE IF EXISTS platform_linked_accounts;
DELETE FROM schema_migrations WHERE name = '0073_platform_linked_accounts';
