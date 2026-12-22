-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0067_mail_domain_catch_all.sql (work item #1704). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #1704: an image that has 0067
-- applies it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Every domain's catch-all goes, and applying 0067 again starts every domain without one: mail to unknown addresses is
-- refused (550 5.1.1) until it is set again. Mail already delivered stays.
ALTER TABLE mail_domains DROP FOREIGN KEY IF EXISTS fk_mail_domains_catch_all;
ALTER TABLE mail_domains DROP KEY IF EXISTS fk_mail_domains_catch_all;
ALTER TABLE mail_domains DROP COLUMN IF EXISTS catch_all_mailbox_id;
DELETE FROM schema_migrations WHERE name = '0067_mail_domain_catch_all';
