-- Slice 2: memberships. A person who is not a platform operator reaches a tenant only through a live
-- membership; its role decides the scopes they hold there (src/Tenancy/Role.php). One live membership
-- per tenant and user: live_user_id is NULL once the row is soft-deleted, so the unique key holds only
-- among live rows. Erasing the tenant or the user erases their memberships (delete rules, docs/PLAN.md
-- section 5).
CREATE TABLE IF NOT EXISTS memberships (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    public_id VARCHAR(40) NOT NULL,
    tenant_id BIGINT UNSIGNED NOT NULL,
    user_id BIGINT UNSIGNED NOT NULL,
    role ENUM('owner','member','viewer') NOT NULL,
    live_user_id BIGINT UNSIGNED AS (IF(deleted_at IS NULL, user_id, NULL)) PERSISTENT,
    version INT UNSIGNED NOT NULL DEFAULT 1,
    created_at DATETIME(3) NOT NULL,
    created_by_type VARCHAR(16) NOT NULL,
    created_by_id BIGINT UNSIGNED NULL,
    created_by_label VARCHAR(254) NOT NULL,
    updated_at DATETIME(3) NOT NULL,
    deleted_at DATETIME(3) NULL,
    deleted_by_type VARCHAR(16) NULL,
    deleted_by_id BIGINT UNSIGNED NULL,
    deleted_by_label VARCHAR(254) NULL,
    UNIQUE KEY uq_memberships_public_id (public_id),
    UNIQUE KEY uq_memberships_live (tenant_id, live_user_id),
    KEY ix_memberships_list (tenant_id, deleted_at, public_id),
    KEY ix_memberships_user (user_id, deleted_at),
    CONSTRAINT fk_memberships_tenant FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT fk_memberships_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
