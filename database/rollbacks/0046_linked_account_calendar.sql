-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0046_linked_account_calendar.sql (work item #1418, slice S1). The migrator only goes
-- forward, so this file is run by hand, and only together with going back to an image from before #1418: an image that
-- has 0046 applies it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- The linked accounts keep their mail and their Google sign-in. What goes is the record of the scopes Google granted
-- and the calendar switch: applying 0046 again leaves every calendar off. Nothing changes at Google: a calendar scope
-- granted stays in the Google account (Security, Third-party apps with account access) until the person removes it.
ALTER TABLE linked_account_sign_ins DROP COLUMN IF EXISTS calendar;
ALTER TABLE linked_accounts DROP COLUMN IF EXISTS calendar_state_reason;
ALTER TABLE linked_accounts DROP COLUMN IF EXISTS calendar_state;
ALTER TABLE linked_accounts DROP COLUMN IF EXISTS calendar_enabled;
ALTER TABLE linked_accounts DROP COLUMN IF EXISTS oauth_scopes;
DELETE FROM schema_migrations WHERE name = '0046_linked_account_calendar';
