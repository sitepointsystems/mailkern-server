-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0050_tenant_domain_icons_source.sql (work item #1480). The migrator only goes forward, so
-- this file is run by hand, and only together with going back to an image from before #1480: an image that has 0050
-- applies it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- The source choice, the request cap and the request count go. A tenant that kept a publishable key (cdn_test) still
-- has it sealed in key_sealed: the older image reads it as a secret key, which logo.dev's API refuses, so remove it
-- first (DELETE /v1/tenants/{tenant}/domain-icons/key) for every tenant with source 'cdn_test'.
ALTER TABLE tenant_domain_icons DROP COLUMN IF EXISTS requests_spent;
ALTER TABLE tenant_domain_icons DROP COLUMN IF EXISTS requests_month;
ALTER TABLE tenant_domain_icons DROP COLUMN IF EXISTS monthly_request_cap;
ALTER TABLE tenant_domain_icons DROP COLUMN IF EXISTS source;
DELETE FROM schema_migrations WHERE name = '0050_tenant_domain_icons_source';
