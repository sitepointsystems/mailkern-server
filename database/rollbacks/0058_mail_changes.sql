-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0058_mail_changes.sql (work item #1548). The migrator only goes forward, so this file is
-- run by hand, and only together with going back to an image from before #1548: an image that has 0058 applies it
-- again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Only the change feed's rows go. mk-mail then sees changes when its cached answers run out, as before #1548; a
-- mk-mail that still polls the feed gets 404 and counts it as no feed.
DROP TABLE IF EXISTS mail_changes;
DELETE FROM schema_migrations WHERE name = '0058_mail_changes';
