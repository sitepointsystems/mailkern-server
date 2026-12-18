-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1418, slice S1 (the plan "a linked Gmail account's calendars under Calendars, both ways"): a linked Gmail
-- account that signs in with Google can bring its calendars as well as its mail. This slice keeps what was granted and
-- whether the calendar is wanted. Nothing reads a calendar yet: that is slice S2.
--
-- On linked_accounts:
--   - oauth_scopes is what Google said it granted at the last sign-in, its scope list as Google gives it (space
--     separated). The scopes are not secret: Google shows them on its consent screen. Null for a password account and
--     for an account signed in before #1418.
--   - calendar_enabled says whether the person wants the account's Google calendars here.
--   - calendar_state is how far that has got. S1 sets pending (the calendar scopes were granted; the sync is S2's) or
--     scope_missing (the calendar was wanted, and Google's consent left its scopes out). Null while it is off.
--   - calendar_state_reason is a short code that says why, for the words the webmail shows. Null without one.
--
-- On linked_account_sign_ins:
--   - calendar says whether the sign-in asks Google for the calendar scopes too, so that the account it makes or signs
--     in again knows whether the calendar was wanted.
--
-- Additive only. Undo: database/rollbacks/0046_linked_account_calendar.sql.
ALTER TABLE linked_accounts ADD COLUMN IF NOT EXISTS oauth_scopes VARCHAR(1024) CHARACTER SET ascii NULL AFTER oauth_access_expires_at;
ALTER TABLE linked_accounts ADD COLUMN IF NOT EXISTS calendar_enabled TINYINT(1) NOT NULL DEFAULT 0 AFTER oauth_scopes;
ALTER TABLE linked_accounts ADD COLUMN IF NOT EXISTS calendar_state VARCHAR(32) CHARACTER SET ascii NULL AFTER calendar_enabled;
ALTER TABLE linked_accounts ADD COLUMN IF NOT EXISTS calendar_state_reason VARCHAR(64) CHARACTER SET ascii NULL AFTER calendar_state;
ALTER TABLE linked_account_sign_ins ADD COLUMN IF NOT EXISTS calendar TINYINT(1) NOT NULL DEFAULT 0 AFTER history_months;
