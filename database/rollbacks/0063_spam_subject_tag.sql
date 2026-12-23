-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0063_spam_subject_tag.sql (work item #1555). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #1555: an image that has 0063
-- applies it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Every tenant's subject tag goes, and applying 0063 again turns tagging off for all. Mail already delivered keeps
-- the subject it was given.
ALTER TABLE mail_spam_policies DROP COLUMN IF EXISTS subject_tag;
DELETE FROM schema_migrations WHERE name = '0063_spam_subject_tag';
