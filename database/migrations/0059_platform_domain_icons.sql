-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1498, of the plan "Mailkern: domain icons from logo.dev" (#1425): one icon store per logo.dev account,
-- with an optional operator key. The owner's answers of 2026-12-19 (question 2066): a new server-wide table, the key
-- sealed with the purpose logo_dev_operator_key, set on a page only platform operators open, audited without the key;
-- it serves every tenant that turns icons on without a key of its own; a monthly cap of 400 credits to start (5000
-- requests in the CDN test mode).
--
-- platform_domain_icons has one row, id 1, inserted here at version 0 (never saved: off, no key, the default caps),
-- so the first save locks a row that is already there. Its columns are those of tenant_domain_icons without the
-- tenant and its never look up list: the switch, the source, the sealed key and who set it, the caps, what logo.dev
-- said of the account, and the status mk-mail's run of the tenants on the key writes back. The icons themselves are
-- in mk-mail's store (icons/shared), not here.
--
-- Additive only. Undo: database/rollbacks/0059_platform_domain_icons.sql.
CREATE TABLE IF NOT EXISTS platform_domain_icons (
    id TINYINT UNSIGNED NOT NULL PRIMARY KEY,
    enabled TINYINT(1) NOT NULL DEFAULT 0,
    source VARCHAR(8) CHARACTER SET ascii NOT NULL DEFAULT 'api',
    key_sealed TEXT CHARACTER SET ascii NULL,
    key_set_at DATETIME(3) NULL,
    key_set_by_label VARCHAR(254) NULL,
    key_refused_at DATETIME(3) NULL,
    monthly_credit_cap INT UNSIGNED NULL DEFAULT 400,
    monthly_request_cap INT UNSIGNED NULL DEFAULT 5000,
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
    requests_month CHAR(7) CHARACTER SET ascii NULL,
    requests_spent INT UNSIGNED NOT NULL DEFAULT 0,
    paused_until DATETIME(3) NULL,
    paused_reason VARCHAR(12) CHARACTER SET ascii NULL,
    version INT UNSIGNED NOT NULL DEFAULT 0,
    updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_by_label VARCHAR(254) NOT NULL DEFAULT '',
    CONSTRAINT chk_platform_domain_icons_one_row CHECK (id = 1)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

INSERT IGNORE INTO platform_domain_icons (id) VALUES (1);
