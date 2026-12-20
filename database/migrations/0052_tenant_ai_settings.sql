-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1465, slice S1 of the plan "Mailkern: AI assist in the mail clients" (#1433): a tenant's AI assist
-- setting. The tenant's own OpenRouter key is the opt-in: without one there is no AI for anyone in the tenant.
--
-- tenant_ai_settings has one row per tenant that ever saved the setting, gone with the tenant.
-- - key_sealed is the tenant's OpenRouter key, sealed with Shared\Crypto\TenantSecret for the area tenant_ai, the tenant
--   and the purpose openrouter_key. It is never in an answer, a log line or the audit; key_set_at and key_set_by_label
--   say when and by whom it was set.
-- - model is the OpenRouter model slug the calls use (S2), checked against OpenRouter's model list when it is saved.
-- - cap_micro_usd is the most the tenant's calls may spend in a calendar month (UTC), in millionths of a US dollar;
--   required, $10 to start.
-- - zero_retention routes the calls only to providers that keep nothing (OpenRouter's zdr), on by default.
-- - region is global (openrouter.ai) or eu (eu.openrouter.ai, OpenRouter's Business plan).
-- - last_error and last_error_at are the status: the last error that needs an admin (a key refused, credits used up, a
--   model no longer offered) and when. Written by the calls (S2), cleared by the change that fixes it.
--
-- Additive only. Undo: database/rollbacks/0052_tenant_ai_settings.sql.
CREATE TABLE IF NOT EXISTS tenant_ai_settings (
    tenant_id BIGINT UNSIGNED NOT NULL PRIMARY KEY,
    key_sealed TEXT CHARACTER SET ascii NULL,
    key_set_at DATETIME(3) NULL,
    key_set_by_label VARCHAR(254) NULL,
    model VARCHAR(200) CHARACTER SET ascii NOT NULL,
    cap_micro_usd BIGINT UNSIGNED NOT NULL DEFAULT 10000000,
    zero_retention TINYINT(1) NOT NULL DEFAULT 1,
    region VARCHAR(10) CHARACTER SET ascii NOT NULL DEFAULT 'global',
    last_error VARCHAR(40) CHARACTER SET ascii NULL,
    last_error_at DATETIME(3) NULL,
    version INT UNSIGNED NOT NULL,
    updated_at DATETIME(3) NOT NULL,
    updated_by_label VARCHAR(254) NOT NULL,
    CONSTRAINT fk_tenant_ai_settings_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
