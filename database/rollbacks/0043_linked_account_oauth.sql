-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0043_linked_account_oauth.sql (work item #1036). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #1036: an image that has 0043 applies
-- it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- An image from before #1036 knows only password accounts, so every account that signs in with Google goes, with its
-- sealed client secret and tokens. Sign-ins that have not come back go too. Nothing changes at Google: the grant stays
-- in the Google account (Security, Third-party apps with account access) until the person removes it there, and the
-- OAuth client stays in their Google Cloud project.
DROP TABLE IF EXISTS linked_account_sign_ins;
DELETE FROM linked_accounts WHERE auth = 'oauth';
ALTER TABLE linked_accounts DROP COLUMN IF EXISTS oauth_access_expires_at;
ALTER TABLE linked_accounts DROP COLUMN IF EXISTS oauth_access_sealed;
ALTER TABLE linked_accounts DROP COLUMN IF EXISTS oauth_secret_sealed;
ALTER TABLE linked_accounts DROP COLUMN IF EXISTS oauth_client_id;
DELETE FROM schema_migrations WHERE name = '0043_linked_account_oauth';
