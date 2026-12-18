-- Work item #345: audit events and daily usage counts are kept 30 days by default (the owner's decision of
-- 2026-12-04; docs/PLAN.md, decisions 10 and 11). The settings live in tenants.retention (JSON, audit_days and
-- usage_days), so no column changes. The hourly purge deletes a tenant's audit events by creation time in
-- batches: this index serves it (and the platform's own events, tenant_id NULL). usage_daily's primary key
-- (tenant_id, day, metric) already serves its purge.
ALTER TABLE audit_events ADD INDEX IF NOT EXISTS ix_audit_events_retention (tenant_id, created_at);
