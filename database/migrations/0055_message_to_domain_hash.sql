-- SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
-- SPDX-License-Identifier: AGPL-3.0-only
--
-- Work item #872, slice S1 (QA report 6, rest): the message search by the domain part of a recipient.
--
-- A recipient is stored encrypted, with to_email_hash (a keyed HMAC of the whole canonical address) to find it. The
-- domain part needs a hash of its own: to_domain_hash is the keyed HMAC of the recipient's canonical domain (ASCII,
-- lowercased; Shared\Crypto\LookupHasher::domain, the same key as to_email_hash), so a search for example.org finds
-- the messages to any address there without the domain ever being stored in clear.
-- - It is filled on send from this migration on. A row from before it stays NULL until the backfill (slice S2) fills
--   it; a NULL row is simply not found by a domain search.
-- - ix_messages_to_domain (tenant_id, to_domain_hash) keeps the search an index lookup within the tenant.
--
-- Additive only. Undo: database/rollbacks/0055_message_to_domain_hash.sql.
ALTER TABLE messages ADD COLUMN IF NOT EXISTS to_domain_hash VARCHAR(64) NULL AFTER to_email_hash;
ALTER TABLE messages ADD KEY IF NOT EXISTS ix_messages_to_domain (tenant_id, to_domain_hash);
