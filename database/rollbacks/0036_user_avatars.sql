-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0036_user_avatars.sql (work item #737). The migrator only goes forward, so this file is
-- run by hand, and only together with going back to an image from before #737: an image that has 0036 applies it
-- again at its next start. Run it with the mariadb client against the Mailkern database. Everyone's uploaded profile
-- picture is lost; people show their initials again. Nothing else changes.
DROP TABLE IF EXISTS user_avatars;
DELETE FROM schema_migrations WHERE name = '0036_user_avatars';
