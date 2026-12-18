-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0041_mailbox_imports.sql (work item #470). The migrator only goes forward, so this file
-- is run by hand, and only together with going back to an image from before #470: an image that has 0041 applies it
-- again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Every import goes, with its sealed sign-in and refresh token; mail already imported stays in the mailboxes. A
-- sign-in given at the source is not revoked by this: revoke the app's access there (for Microsoft 365, in the
-- account's "My apps" or the tenant's Enterprise applications) if it should end.
DROP TABLE IF EXISTS mailbox_imports;
DELETE FROM schema_migrations WHERE name = '0041_mailbox_imports';
