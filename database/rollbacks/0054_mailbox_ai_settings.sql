-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0054_mailbox_ai_settings.sql (work item #1467). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #1467: an image that has 0054 applies
-- it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Every mailbox user's own AI assist setting goes: a user who turned AI off has it on again once the tenant has a key,
-- and every user sees the statement again before the first call.
DROP TABLE IF EXISTS mailbox_ai_settings;
DELETE FROM schema_migrations WHERE name = '0054_mailbox_ai_settings';
