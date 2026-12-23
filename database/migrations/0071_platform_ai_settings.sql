-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1880, slice S1 of the plan "Mailkern: platform-wide AI assist key": one OpenRouter key of the platform
-- operator that serves every tenant without a key of its own, unless the tenant switched AI assist off.
--
-- platform_ai_settings has one row, id 1, inserted here at version 0 (never saved: off, no key).
-- - key_sealed is sealed with Shared\Crypto\TenantSecret for the area tenant_ai, "platform" in the place of a tenant and
--   the purpose openrouter_operator_key, so it never opens as a tenant's key. Never in an answer, a log or the audit.
-- - cap_micro_usd is the most all tenants on the key may spend together in a calendar month (UTC). It has no default:
--   while it is NULL the key serves no one, so the operator decides what the platform pays.
-- - tenant_cap_micro_usd is the most one tenant may spend of it, $10 to start.
-- - spent_month and spent_micro_usd count the month's spend on the key. The count is kept here and not summed from
--   tenant_ai_usage, whose rows go with an erased tenant although the money is spent.
-- - the other columns are those of tenant_ai_settings.
--
-- tenant_ai_settings.enabled is the tenant's switch: on for every tenant, 0 means no AI, on any key.
-- tenant_ai_usage.platform_spent_micro_usd and platform_actions are the part of the row's totals that ran on the
-- platform's key.
--
-- Additive only. Undo: database/rollbacks/0071_platform_ai_settings.sql.
CREATE TABLE IF NOT EXISTS platform_ai_settings (
    id TINYINT UNSIGNED NOT NULL PRIMARY KEY,
    enabled TINYINT(1) NOT NULL DEFAULT 0,
    key_sealed TEXT CHARACTER SET ascii NULL,
    key_set_at DATETIME(3) NULL,
    key_set_by_label VARCHAR(254) NULL,
    model VARCHAR(200) CHARACTER SET ascii NOT NULL DEFAULT '',
    cap_micro_usd BIGINT UNSIGNED NULL,
    tenant_cap_micro_usd BIGINT UNSIGNED NOT NULL DEFAULT 10000000,
    zero_retention TINYINT(1) NOT NULL DEFAULT 1,
    region VARCHAR(10) CHARACTER SET ascii NOT NULL DEFAULT 'global',
    spent_month CHAR(7) CHARACTER SET ascii NULL,
    spent_micro_usd BIGINT UNSIGNED NOT NULL DEFAULT 0,
    last_error VARCHAR(40) CHARACTER SET ascii NULL,
    last_error_at DATETIME(3) NULL,
    version INT UNSIGNED NOT NULL DEFAULT 0,
    updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_by_label VARCHAR(254) NOT NULL DEFAULT '',
    CONSTRAINT chk_platform_ai_settings_one_row CHECK (id = 1)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

INSERT IGNORE INTO platform_ai_settings (id) VALUES (1);

ALTER TABLE tenant_ai_settings ADD COLUMN IF NOT EXISTS enabled TINYINT(1) NOT NULL DEFAULT 1 AFTER tenant_id;

ALTER TABLE tenant_ai_usage
    ADD COLUMN IF NOT EXISTS platform_spent_micro_usd BIGINT UNSIGNED NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS platform_actions INT UNSIGNED NOT NULL DEFAULT 0;
