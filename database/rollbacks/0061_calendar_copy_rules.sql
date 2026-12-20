-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0061_calendar_copy_rules.sql (work item #1144, slice S2). The migrator only goes forward,
-- so this file is run by hand, and only together with going back to an image from before #1144 S2: an image that has
-- 0061 applies it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- The rules go; the copies they made stay in the calendars as ordinary events until they are removed by hand (an image
-- from before S2 does not run or remove them). Remove the rules over the API first to have their copies removed too.
DROP TABLE IF EXISTS calendar_copy_rules;
DELETE FROM schema_migrations WHERE name = '0061_calendar_copy_rules';
