-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0071_platform_ai_settings.sql (work item #1880). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #1880: an image that has 0071 applies
-- it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- The platform's key goes, sealed, with its caps and its count of the month. A tenant without a key of its own has no
-- AI assist any more. Every tenant's off switch goes too: a tenant that switched AI assist off but keeps a key and a
-- model of its own has it ON again under the older image, so remove such a key first. The platform's key still works
-- at OpenRouter until it is deleted there.
ALTER TABLE tenant_ai_usage DROP COLUMN IF EXISTS platform_actions, DROP COLUMN IF EXISTS platform_spent_micro_usd;
ALTER TABLE tenant_ai_settings DROP COLUMN IF EXISTS enabled;
DROP TABLE IF EXISTS platform_ai_settings;
DELETE FROM schema_migrations WHERE name = '0071_platform_ai_settings';
