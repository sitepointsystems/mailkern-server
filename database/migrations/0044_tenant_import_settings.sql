-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #1095 (docs/MAILSERVER.md section 7, M8.5): the app registered in Microsoft Entra that a company's imports
-- from Microsoft 365 sign in with, set by its owners instead of in the mail server's environment.
--
-- tenant_import_settings has one row per tenant that ever set its import settings, gone with the tenant.
-- m365_client_id is the app's Application (client) ID; NULL when the tenant has none, and its imports then use the
-- mail server's own app. m365_tenant is the Directory (tenant) ID or a domain of it; NULL for an app that takes any
-- organisation. Neither is a secret: the app is a public client and has none.
--
-- The two columns on mailbox_imports are the app an import was started with, copied from the settings then: the
-- sign-in's poll and the refresh of its token need that same app, whatever the settings say later. Both NULL is the
-- mail server's own app, which every import from before this migration used.
--
-- Additive only. Undo: database/rollbacks/0044_tenant_import_settings.sql.
CREATE TABLE IF NOT EXISTS tenant_import_settings (
    tenant_id BIGINT UNSIGNED NOT NULL PRIMARY KEY,
    m365_client_id VARCHAR(36) NULL,
    m365_tenant VARCHAR(253) NULL,
    version INT UNSIGNED NOT NULL,
    updated_at DATETIME(3) NOT NULL,
    updated_by_label VARCHAR(254) NOT NULL,
    CONSTRAINT fk_tenant_import_settings_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

ALTER TABLE mailbox_imports ADD COLUMN IF NOT EXISTS m365_client_id VARCHAR(36) NULL AFTER source;
ALTER TABLE mailbox_imports ADD COLUMN IF NOT EXISTS m365_tenant VARCHAR(253) NULL AFTER m365_client_id;
