-- Slice 13: retention (docs/PLAN.md, section 9, and decision 10). Each tenant may set how long message bodies
-- and the ledger are kept; the hourly retention job purges what is older, in small batches.
--
-- tenants.retention: JSON {"message_bodies_days": n|null, "ledger_days": n|null}; null keeps the parent's
-- setting for a child tenant, else Mailkern's default (3 and 30 days).
-- message_bodies.purged_at: the body's MIME was emptied by retention; the row stays while a message uses it.
ALTER TABLE tenants ADD COLUMN IF NOT EXISTS retention TEXT NULL AFTER limits;

ALTER TABLE message_bodies ADD COLUMN IF NOT EXISTS purged_at DATETIME(3) NULL AFTER created_at;

ALTER TABLE message_bodies ADD KEY IF NOT EXISTS ix_message_bodies_retention (tenant_id, purged_at, created_at);

ALTER TABLE messages ADD KEY IF NOT EXISTS ix_messages_retention (tenant_id, created_at);

ALTER TABLE webhook_deliveries ADD KEY IF NOT EXISTS ix_webhook_deliveries_retention (tenant_id, created_at);

ALTER TABLE usage_subjects ADD KEY IF NOT EXISTS ix_usage_subjects_retention (tenant_id, created_at);

ALTER TABLE provider_raw_events ADD KEY IF NOT EXISTS ix_provider_raw_events_retention (tenant_id, received_at);
