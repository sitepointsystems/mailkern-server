-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0062_mail_store_erasures.sql (work item #1571). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #1546: an image that has 0062
-- applies it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- The erasures still pending are lost with it: their mail stays in mk-mail's store until its daily sweep of
-- leftovers (#1573) finds them, and the list of erased store ids for a restore of the whole server is gone too.
DROP TABLE IF EXISTS mail_store_erasures;
DELETE FROM schema_migrations WHERE name = '0062_mail_store_erasures';
