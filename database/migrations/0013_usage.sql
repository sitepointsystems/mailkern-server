-- Usage (docs/PLAN.md, slice 10, R9). A tenant's limits, as JSON on the tenant, edited through the tenant's
-- update: {"daily_messages": <messages SES may accept for the tenant per UTC day>} with null for no limit.
-- NULL (every existing tenant) means no limits. Tenancy\SendingPolicy enforces them: a tenant at its daily
-- limit has its messages held with the reason, until the next UTC day or a higher limit.
ALTER TABLE tenants ADD COLUMN IF NOT EXISTS limits TEXT NULL AFTER status;

-- usage_daily (slice 7) is read by day across tenants by operators: GET /v1/usage without a tenant.
ALTER TABLE usage_daily ADD INDEX IF NOT EXISTS ix_usage_daily_day (day, tenant_id, metric);
