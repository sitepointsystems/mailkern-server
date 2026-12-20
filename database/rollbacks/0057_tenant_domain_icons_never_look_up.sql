-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0057_tenant_domain_icons_never_look_up.sql (work item #1492). The migrator only goes
-- forward, so this file is run by hand, and only together with going back to an image from before #1492: an image that
-- has 0057 applies it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Every tenant's "never look up" list goes. The older image does not know of it, so its mk-mail looks those domains up
-- again while a tenant's setting is on: before running this, tell the tenants with a list, or turn their setting off.
ALTER TABLE tenant_domain_icons DROP COLUMN IF EXISTS never_look_up;
DELETE FROM schema_migrations WHERE name = '0057_tenant_domain_icons_never_look_up';
