-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1480, slice S2 of the plan "Mailkern: domain icons from logo.dev", with the owner's CDN test mode of
-- 2026-12-18 (plan note "Domain icons: CDN test mode").
--
-- - source is where mk-mail gets the icons: 'api' (logo.dev's API with the secret key sk_, the default, as in S1) or
--   'cdn_test' (img.logo.dev with a publishable key pk_, for a test with the tenant's own account only: logo.dev's fair
--   use does not allow a server to fetch CDN images). key_sealed holds the key of the source chosen.
-- - monthly_request_cap is the most img.logo.dev requests Mailkern makes in a calendar month (UTC) in cdn_test mode;
--   NULL is up to what logo.dev allows. Every row starts at 5,000.
-- - requests_month (YYYY-MM) and requests_spent are what mk-mail reports it asked of the CDN that month.
--
-- Additive only; every row keeps source 'api', so nothing changes for a tenant until its owner picks the test mode.
-- Undo: database/rollbacks/0050_tenant_domain_icons_source.sql.
ALTER TABLE tenant_domain_icons ADD COLUMN IF NOT EXISTS source VARCHAR(8) CHARACTER SET ascii NOT NULL DEFAULT 'api' AFTER enabled;
ALTER TABLE tenant_domain_icons ADD COLUMN IF NOT EXISTS monthly_request_cap INT UNSIGNED NULL DEFAULT 5000 AFTER monthly_credit_cap;
ALTER TABLE tenant_domain_icons ADD COLUMN IF NOT EXISTS requests_month CHAR(7) CHARACTER SET ascii NULL AFTER credits_spent;
ALTER TABLE tenant_domain_icons ADD COLUMN IF NOT EXISTS requests_spent INT UNSIGNED NOT NULL DEFAULT 0 AFTER requests_month;
