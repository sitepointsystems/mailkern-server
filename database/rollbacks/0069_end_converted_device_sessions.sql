-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes nothing of database/migrations/0069_end_converted_device_sessions.sql (work item #1774): the sessions it signed
-- out do not come back, and those people sign in once. No table was changed, so an image from before #1774 runs without
-- this file. It only forgets that 0069 ran, so that an image with 0069 also signs out the sessions the older image
-- converted in between. Run it by hand with the mariadb client against the Mailkern database.
DELETE FROM schema_migrations WHERE name = '0069_end_converted_device_sessions';
