-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0045_virus_policy.sql (work item #1098). The migrator only goes forward, so this file is
-- run by hand, and only together with going back to an image from before #1098: an image that has 0045 applies it
-- again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Every tenant's virus settings go, and applying 0045 again gives them the defaults. Empty the mail server's
-- MK_MAIL_SCAN_ADDR first, or go back to its older image too. No mail is touched: what is held stays held.
ALTER TABLE mail_spam_policies DROP COLUMN IF EXISTS virus_outbound;
ALTER TABLE mail_spam_policies DROP COLUMN IF EXISTS virus_unscanned;
ALTER TABLE mail_spam_policies DROP COLUMN IF EXISTS virus_action;
ALTER TABLE mail_spam_policies DROP COLUMN IF EXISTS virus_scan;
DELETE FROM schema_migrations WHERE name = '0045_virus_policy';
