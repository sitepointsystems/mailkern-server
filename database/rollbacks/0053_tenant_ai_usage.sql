-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0053_tenant_ai_usage.sql (work item #1465). The migrator only goes forward, so this file is
-- run by hand, and only together with going back to an image from before #1465: an image that has 0053 applies it again
-- at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Every tenant's monthly AI assist spend goes. OpenRouter keeps its own record of each key's spend.
DROP TABLE IF EXISTS tenant_ai_usage;
DELETE FROM schema_migrations WHERE name = '0053_tenant_ai_usage';
