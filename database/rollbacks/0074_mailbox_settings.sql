-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0074_mailbox_settings.sql (work item #2235). The migrator only goes forward, so this file
-- is run by hand, and only together with going back to an image from before #2235: an image that has 0074 applies it
-- again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Every mailbox's saved settings document goes. Each device keeps its own copy of its settings.
DROP TABLE IF EXISTS mailbox_settings;
DELETE FROM schema_migrations WHERE name = '0074_mailbox_settings';
