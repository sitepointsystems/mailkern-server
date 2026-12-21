-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1648 (plan #1647, S1): the native apps stay signed in. A session is now one of two kinds:
-- - browser: as before, it ends 12 hours after its last use or 14 days after the sign-in (expires_at);
-- - device: a session of a Mailkern app (its user agent carries MailkernApp/<platform>), which time never ends. It ends
--   at sign-out, when a person signs it out from the device list or the mailbox page, when the mailbox's password
--   changes, and with the mailbox. Its expires_at is set far ahead and never read.
-- The two kinds are counted apart: at most 20 of each a mailbox. platform is the marker's platform (ios, android,
-- windows, macos, linux, …), device_name what the app or the person calls the device; both empty for a browser.
-- Every existing session is a browser session. Undo: database/rollbacks/0066_mailbox_device_sessions.sql.
ALTER TABLE mailbox_web_sessions
    ADD COLUMN IF NOT EXISTS kind ENUM('browser', 'device') NOT NULL DEFAULT 'browser' AFTER token_hash,
    ADD COLUMN IF NOT EXISTS platform VARCHAR(16) NULL AFTER kind,
    ADD COLUMN IF NOT EXISTS device_name VARCHAR(100) NULL AFTER platform,
    ADD KEY IF NOT EXISTS idx_mailbox_web_sessions_kind (mailbox_id, kind, last_seen_at);
