-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1465, slice S1 of the plan "Mailkern: AI assist in the mail clients" (#1433): what a tenant's AI assist
-- spent in a calendar month (UTC), against the cap in tenant_ai_settings.
--
-- tenant_ai_usage has one row per tenant and month (YYYY-MM) with a use, gone with the tenant: spent_micro_usd is what
-- OpenRouter reported the calls cost, in millionths of a US dollar, and actions is how many there were. No text, no
-- address and no message is kept here. The calls (S2) write it; the task tenant_ai_usage.prune removes the months
-- older than 13 (TenantAiUsagePruneTask).
--
-- Additive only. Undo: database/rollbacks/0053_tenant_ai_usage.sql.
CREATE TABLE IF NOT EXISTS tenant_ai_usage (
    tenant_id BIGINT UNSIGNED NOT NULL,
    month CHAR(7) CHARACTER SET ascii NOT NULL,
    spent_micro_usd BIGINT UNSIGNED NOT NULL DEFAULT 0,
    actions INT UNSIGNED NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, month),
    KEY idx_tenant_ai_usage_month (month),
    CONSTRAINT fk_tenant_ai_usage_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
