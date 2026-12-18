<?php

declare(strict_types=1);

namespace Mailkern\Tenants;

use Mailkern\Db\ResourceRepository;
use Mailkern\Users\UserPictureRepository;

/** @extends ResourceRepository<Tenant> */
final class TenantRepository extends ResourceRepository
{
    public const string PREFIX = 'tnt';

    protected function table(): string
    {
        return 'tenants';
    }

    protected function prefix(): string
    {
        return self::PREFIX;
    }

    protected function tenantScoped(): bool
    {
        return false;
    }

    protected function searchColumns(): array
    {
        return ['name', 'public_id'];
    }

    /**
     * Every read carries the parent's public id, status and deletion (slice 12): children inherit them; and the
     * parent's retention (slice 13) and soft bounce rule (#291), which a child without a setting of its own keeps.
     */
    protected function source(): string
    {
        return '(SELECT t.*, p.public_id AS parent_public_id, p.status AS parent_status, p.deleted_at AS parent_deleted_at, p.retention AS parent_retention, p.soft_bounces AS parent_soft_bounces'
            . ' FROM tenants t LEFT JOIN tenants p ON p.id = t.parent_tenant_id) AS tenants_with_parent';
    }

    protected function hydrate(array $row): object
    {
        return Tenant::fromRow($row);
    }

    /** @return list<int> every tenant, deleted ones included, for the retention job: retention applies until erasure */
    public function allIds(): array
    {
        return array_map('intval', $this->db->column('SELECT id FROM tenants ORDER BY id'));
    }

    public function byId(int $id): ?Tenant
    {
        $row = $this->db->row("SELECT * FROM {$this->source()} WHERE id = ?", [$id]);
        return $row === null ? null : Tenant::fromRow($row);
    }

    /** @return list<int> the parent's children that are not deleted */
    public function liveChildIds(int $parentId): array
    {
        return array_map('intval', $this->db->column('SELECT id FROM tenants WHERE parent_tenant_id = ? AND deleted_at IS NULL ORDER BY id', [$parentId]));
    }

    /** Children of the tenant, soft-deleted ones included: they block erasing it. */
    public function childCount(int $parentId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM tenants WHERE parent_tenant_id = ?', [$parentId]);
    }

    /** @return array<string, int> */
    public function childCounts(int $tenantId): array
    {
        return [
            'child_tenants' => $this->childCount($tenantId),
            'api_keys' => (int) $this->db->value('SELECT COUNT(*) FROM api_keys WHERE tenant_id = ?', [$tenantId]),
            'memberships' => (int) $this->db->value('SELECT COUNT(*) FROM memberships WHERE tenant_id = ?', [$tenantId]),
            'ses_connections' => (int) $this->db->value('SELECT COUNT(*) FROM ses_connections WHERE tenant_id = ?', [$tenantId]),
            'ses_quota_samples' => (int) $this->db->value('SELECT COUNT(*) FROM ses_quota_samples WHERE tenant_id = ?', [$tenantId]),
            'sending_domains' => (int) $this->db->value('SELECT COUNT(*) FROM sending_domains WHERE tenant_id = ?', [$tenantId]),
            'dns_records' => (int) $this->db->value('SELECT COUNT(*) FROM dns_records WHERE tenant_id = ?', [$tenantId]),
            'mail_domains' => (int) $this->db->value('SELECT COUNT(*) FROM mail_domains WHERE tenant_id = ?', [$tenantId]),
            'mailboxes' => (int) $this->db->value('SELECT COUNT(*) FROM mailboxes WHERE tenant_id = ?', [$tenantId]),
            'held_mailboxes' => (int) $this->db->value('SELECT COUNT(*) FROM mailboxes WHERE tenant_id = ? AND hold_at IS NOT NULL', [$tenantId]),
            'suppressions' => (int) $this->db->value('SELECT COUNT(*) FROM suppressions WHERE tenant_id = ?', [$tenantId]),
            'messages' => (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE tenant_id = ?', [$tenantId]),
            'sending_messages' => (int) $this->db->value("SELECT COUNT(*) FROM messages WHERE tenant_id = ? AND state IN ('preparing','sending')", [$tenantId]),
            'message_bodies' => (int) $this->db->value('SELECT COUNT(*) FROM message_bodies WHERE tenant_id = ?', [$tenantId]),
            'delivery_attempts' => (int) $this->db->value('SELECT COUNT(*) FROM delivery_attempts WHERE tenant_id = ?', [$tenantId]),
            'delivery_events' => (int) $this->db->value('SELECT COUNT(*) FROM delivery_events WHERE tenant_id = ?', [$tenantId]),
            'raw_events' => (int) $this->db->value('SELECT COUNT(*) FROM provider_raw_events WHERE tenant_id = ?', [$tenantId]),
            'webhook_endpoints' => (int) $this->db->value('SELECT COUNT(*) FROM webhook_endpoints WHERE tenant_id = ?', [$tenantId]),
            'webhook_deliveries' => (int) $this->db->value('SELECT COUNT(*) FROM webhook_deliveries WHERE tenant_id = ?', [$tenantId]),
            'outbox_events' => (int) $this->db->value('SELECT COUNT(*) FROM outbox_events WHERE tenant_id = ?', [$tenantId]),
            'notices' => (int) $this->db->value('SELECT COUNT(*) FROM notices WHERE tenant_id = ?', [$tenantId]),
            'usage_days' => (int) $this->db->value('SELECT COUNT(*) FROM usage_daily WHERE tenant_id = ?', [$tenantId]),
            'mail_trace_events' => (int) $this->db->value('SELECT COUNT(*) FROM mail_trace_events WHERE tenant_id = ?', [$tenantId]),
            'audit_events' => (int) $this->db->value('SELECT COUNT(*) FROM audit_events WHERE tenant_id = ?', [$tenantId]),
            'queued_jobs' => (int) $this->db->value("SELECT COUNT(*) FROM jobs WHERE tenant_id = ? AND state <> 'running'", [$tenantId]),
            'running_jobs' => (int) $this->db->value("SELECT COUNT(*) FROM jobs WHERE tenant_id = ? AND state = 'running'", [$tenantId]),
            'user_pictures' => (new UserPictureRepository($this->db))->countLeftByTenantErase($tenantId),
        ];
    }

    /**
     * Erase the tenant's jobs that are not running (with their attempts and dead letters) and its sending
     * domains (their records and key restrictions go with them), then the tenant; the foreign keys take its
     * keys, memberships, SES connections and audit events. The domains go first and on their own: a domain
     * holds its connection (ON DELETE RESTRICT), so the cascade from the tenant must not meet it. The message
     * bodies go before them, taking their messages, attempts and events along (one path, not several cascades
     * meeting); usage goes with the tenant. The profile pictures of the people the erase leaves without any tenant
     * go first (work item #737), while their memberships still say who they are.
     */
    public function eraseWithChildren(int $tenantId): void
    {
        (new UserPictureRepository($this->db))->deleteLeftByTenantErase($tenantId);
        $this->db->execute('DELETE FROM message_bodies WHERE tenant_id = ?', [$tenantId]);
        $this->db->execute('DELETE FROM sending_domains WHERE tenant_id = ?', [$tenantId]);
        $this->db->execute("DELETE a FROM job_attempts a JOIN jobs j ON j.id = a.job_id WHERE j.tenant_id = ? AND j.state <> 'running'", [$tenantId]);
        $this->db->execute("DELETE d FROM dead_letters d JOIN jobs j ON j.id = d.job_id WHERE j.tenant_id = ? AND j.state <> 'running'", [$tenantId]);
        $this->db->execute("DELETE FROM jobs WHERE tenant_id = ? AND state <> 'running'", [$tenantId]);
        $this->hardDelete($tenantId);
    }
}
