-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0056_ses_feedback_endpoint.sql (work item #785). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #785: an image that has 0056 applies
-- it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- Only the record of where each connection's feedback was subscribed goes, and with it the connection page's warning.
-- The subscriptions themselves stay in SNS, and feedback keeps arriving.
ALTER TABLE ses_connections DROP COLUMN IF EXISTS feedback_endpoint;
DELETE FROM schema_migrations WHERE name = '0056_ses_feedback_endpoint';
