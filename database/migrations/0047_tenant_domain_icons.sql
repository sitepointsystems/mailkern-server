-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1425, slice S1 of the plan "Mailkern: domain icons from logo.dev": a tenant's own logo.dev secret key and
-- the switch that lets mk-mail look up the icons of its senders' and contacts' domains with it (slice S2).
--
-- tenant_domain_icons has one row per tenant that ever saved the setting, gone with the tenant.
-- - enabled is the tenant's opt-in, off by default: nothing is sent to logo.dev without it.
-- - key_sealed is the logo.dev secret key (sk_), sealed with Shared\Crypto\Encryptor for the tenant and the purpose
--   logo_dev_key. It is opened only for mk-mail's internal call; it is never in an answer, a log line or the audit.
--   key_set_at and key_set_by_label say when and by whom; key_refused_at is when logo.dev last refused it (S2).
-- - monthly_credit_cap is the most logo.dev API credits Mailkern spends in a calendar month (UTC); NULL is up to what
--   logo.dev allows. A first save takes 400 (200 logos), below the free plan's 500.
-- - account_* is what logo.dev's GET /v2/account answered when the key was last checked (not billed).
-- - The status columns are written by mk-mail's lookups (S2): the last run, the icons found, the domains without a
--   logo, the credits spent in credits_month (YYYY-MM), and the pause until the credits renew or the cap's month ends.
--
-- Additive only. Undo: database/rollbacks/0047_tenant_domain_icons.sql.
CREATE TABLE IF NOT EXISTS tenant_domain_icons (
    tenant_id BIGINT UNSIGNED NOT NULL PRIMARY KEY,
    enabled TINYINT(1) NOT NULL DEFAULT 0,
    key_sealed TEXT CHARACTER SET ascii NULL,
    key_set_at DATETIME(3) NULL,
    key_set_by_label VARCHAR(254) NULL,
    key_refused_at DATETIME(3) NULL,
    monthly_credit_cap INT UNSIGNED NULL,
    account_plan VARCHAR(20) CHARACTER SET ascii NULL,
    account_credits_remaining INT NULL,
    account_monthly_allowance INT UNSIGNED NULL,
    account_renews_at DATETIME(3) NULL,
    account_checked_at DATETIME(3) NULL,
    last_run_at DATETIME(3) NULL,
    icons_found INT UNSIGNED NOT NULL DEFAULT 0,
    domains_without_logo INT UNSIGNED NOT NULL DEFAULT 0,
    credits_month CHAR(7) CHARACTER SET ascii NULL,
    credits_spent INT UNSIGNED NOT NULL DEFAULT 0,
    paused_until DATETIME(3) NULL,
    paused_reason VARCHAR(12) CHARACTER SET ascii NULL,
    version INT UNSIGNED NOT NULL,
    updated_at DATETIME(3) NOT NULL,
    updated_by_label VARCHAR(254) NOT NULL,
    CONSTRAINT fk_tenant_domain_icons_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
