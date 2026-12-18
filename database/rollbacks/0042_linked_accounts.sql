-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0042_linked_accounts.sql (work item #1031). The migrator only goes forward, so this file
-- is run by hand, and only together with going back to an image from before #1031: an image that has 0042 applies it
-- again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Every linked account goes, with its sealed password. Nothing is changed at the other provider: an app password made
-- there for Mailkern stays valid until it is revoked there (for Gmail, in the Google account's App passwords).
DROP TABLE IF EXISTS linked_accounts;
DELETE FROM schema_migrations WHERE name = '0042_linked_accounts';
