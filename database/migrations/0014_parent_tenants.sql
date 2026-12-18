-- Parent tenants (docs/PLAN.md, slice 12). One level: a tenant may have a parent, and a tenant with a parent
-- has no children of its own. A parent's API key with the tenants scopes creates and manages its children,
-- their keys, connections and domains; a parent's members reach its children with their role there.
-- NULL (every existing tenant) means a top-level tenant.
--
-- Delete rule (section 5): a parent cannot be erased while it has a child, soft-deleted ones included, so the
-- foreign key restricts; the service names the children in the preview first.
ALTER TABLE tenants ADD COLUMN IF NOT EXISTS parent_tenant_id BIGINT UNSIGNED NULL AFTER id;
ALTER TABLE tenants ADD INDEX IF NOT EXISTS ix_tenants_parent (parent_tenant_id, deleted_at, public_id);
ALTER TABLE tenants ADD CONSTRAINT fk_tenants_parent FOREIGN KEY (parent_tenant_id) REFERENCES tenants (id) ON DELETE RESTRICT;
