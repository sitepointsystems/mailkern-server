-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0037_mailbox_web_sessions.sql (work item #687). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #687: an image that has 0037 applies
-- it again at its next start. Run it with the mariadb client against the Mailkern database. Every mailbox owner
-- signed in through a browser is signed out. Nothing else changes.
DROP TABLE IF EXISTS mailbox_web_sessions;
DELETE FROM schema_migrations WHERE name = '0037_mailbox_web_sessions';
