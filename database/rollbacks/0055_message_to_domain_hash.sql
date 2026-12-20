-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Undoes database/migrations/0055_message_to_domain_hash.sql (work item #872). The migrator only goes forward, so this
-- file is run by hand, and only together with going back to an image from before #872: an image that has 0055 applies
-- it again at its next start. Run it with the mariadb client against the Mailkern database.
--
-- The recipient domain hashes go, and with them the search by a recipient's domain. Nothing else is lost: each hash
-- is made again from the encrypted recipient by the backfill once 0055 is applied again.
ALTER TABLE messages DROP KEY IF EXISTS ix_messages_to_domain;
ALTER TABLE messages DROP COLUMN IF EXISTS to_domain_hash;
DELETE FROM schema_migrations WHERE name = '0055_message_to_domain_hash';
