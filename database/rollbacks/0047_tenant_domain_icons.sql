-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0047_tenant_domain_icons.sql (work item #1425). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #1425: an image that has 0047 applies
-- it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Every tenant's domain icon setting goes: the switch, the cap and the sealed logo.dev key (the tenant has the key at
-- logo.dev to enter again). Nothing changes at logo.dev.
DROP TABLE IF EXISTS tenant_domain_icons;
DELETE FROM schema_migrations WHERE name = '0047_tenant_domain_icons';
