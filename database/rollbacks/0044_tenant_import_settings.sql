-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0044_tenant_import_settings.sql (work item #1095). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #1095: an image that has 0044 applies
-- it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Every company's Microsoft 365 app goes (two ids, no secret: they are in the company's Entra to enter again). An
-- import under way that signed in with such an app fails at its next token refresh (sign_in_revoked), because the older
-- image asks with the mail server's own app: cancel those first, and start them again after. Mail already imported
-- stays. Nothing changes at Microsoft.
ALTER TABLE mailbox_imports DROP COLUMN IF EXISTS m365_tenant;
ALTER TABLE mailbox_imports DROP COLUMN IF EXISTS m365_client_id;
DROP TABLE IF EXISTS tenant_import_settings;
DELETE FROM schema_migrations WHERE name = '0044_tenant_import_settings';
