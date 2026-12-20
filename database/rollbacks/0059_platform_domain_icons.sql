-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0059_platform_domain_icons.sql (work item #1498). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #1498: an image that has 0059
-- applies it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- The operator key goes, sealed, with its caps and status. The older image puts no tenant on it, so a tenant without
-- a key of its own looks nothing up any more; the icons already found stay in mk-mail's shared store (icons/shared)
-- but the older image does not serve them, and a tenant gets its icons again only with a key of its own. The key
-- still works at logo.dev until it is rotated there.
DROP TABLE IF EXISTS platform_domain_icons;
DELETE FROM schema_migrations WHERE name = '0059_platform_domain_icons';
