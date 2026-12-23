-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0066_mailbox_device_sessions.sql (work item #1648). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #1648: an image that has 0066
-- applies it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- The device sessions are deleted first: an older build would read their far-ahead expires_at as a browser session's,
-- so the apps sign in once more after going back. Browser sessions stay as they are.
DELETE FROM mailbox_web_sessions WHERE kind = 'device';
ALTER TABLE mailbox_web_sessions
    DROP KEY IF EXISTS idx_mailbox_web_sessions_kind,
    DROP COLUMN IF EXISTS device_name,
    DROP COLUMN IF EXISTS platform,
    DROP COLUMN IF EXISTS kind;
DELETE FROM schema_migrations WHERE name = '0066_mailbox_device_sessions';
