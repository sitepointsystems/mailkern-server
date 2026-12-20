-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0052_tenant_ai_settings.sql (work item #1465). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #1465: an image that has 0052 applies
-- it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Every tenant's AI assist setting goes: the model, the cap and the sealed OpenRouter key (the tenant has the key at
-- OpenRouter to enter again). Nothing changes at OpenRouter.
DROP TABLE IF EXISTS tenant_ai_settings;
DELETE FROM schema_migrations WHERE name = '0052_tenant_ai_settings';
