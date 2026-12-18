<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\ResourceRepository;

/** @extends ResourceRepository<MailDomain> */
final class MailDomainRepository extends ResourceRepository
{
    protected function table(): string
    {
        return 'mail_domains';
    }

    protected function prefix(): string
    {
        return MailDirectory::DOMAIN_PREFIX;
    }

    protected function tenantScoped(): bool
    {
        return true;
    }

    protected function searchColumns(): array
    {
        return ['domain', 'public_id'];
    }

    protected function source(): string
    {
        return '(SELECT d.*,'
            . ' (SELECT COUNT(*) FROM mailboxes m WHERE m.mail_domain_id = d.id AND m.deleted_at IS NULL) AS live_mailboxes,'
            . ' (SELECT COUNT(*) FROM mailboxes m WHERE m.mail_domain_id = d.id AND m.deleted_at IS NOT NULL) AS deleted_mailboxes'
            . ' FROM mail_domains d) AS src';
    }

    protected function hydrate(array $row): object
    {
        return MailDomain::fromRow($row);
    }

    /** Whether a live mail domain of this name exists in any tenant, other than $exceptId: a domain is one tenant's only. */
    public function liveDomainTaken(string $domain, int $exceptId = 0): bool
    {
        return $this->db->value('SELECT id FROM mail_domains WHERE live_domain = ? AND id <> ?', [$domain, $exceptId]) !== null;
    }

    /** The tenant's live mail domain of this name, or null. */
    public function liveByName(int $tenantId, string $domain): ?MailDomain
    {
        $row = $this->db->row("SELECT * FROM {$this->source()} WHERE tenant_id = ? AND live_domain = ?", [$tenantId, strtolower($domain)]);
        return $row === null ? null : MailDomain::fromRow($row);
    }

    /** A domain by its row id, deleted or not, or null. */
    public function byId(int $id): ?MailDomain
    {
        $row = $this->db->row("SELECT * FROM {$this->source()} WHERE id = ?", [$id]);
        return $row === null ? null : MailDomain::fromRow($row);
    }

    /**
     * Live domains of live tenants due for the scheduled check (M5.1), longest unchecked first: never checked, not
     * complete and last checked before $soon, or complete and last checked before $late.
     *
     * @return list<int> row ids
     */
    public function dueForCheck(string $soon, string $late, int $limit): array
    {
        // A deleted tenant's domains (or a deleted parent's) are not due: they would take a place in every batch.
        $rows = $this->db->rows(
            'SELECT d.id FROM mail_domains d JOIN tenants t ON t.id = d.tenant_id LEFT JOIN tenants p ON p.id = t.parent_tenant_id'
            . ' WHERE d.deleted_at IS NULL AND t.deleted_at IS NULL AND (p.id IS NULL OR p.deleted_at IS NULL)'
            . " AND (d.checked_at IS NULL OR (d.dns_status <> 'complete' AND d.checked_at < ?) OR d.checked_at < ?)"
            . ' ORDER BY d.checked_at IS NOT NULL, d.checked_at, d.id LIMIT ' . max(1, $limit),
            [$soon, $late],
        );
        return array_map(static fn (array $r): int => (int) $r['id'], $rows);
    }

    /** Keep the summary of a check. The version stays: a check is not an edit. */
    public function recordCheck(int $id, string $status, string $at): void
    {
        $this->db->execute('UPDATE mail_domains SET dns_status = ?, checked_at = ? WHERE id = ?', [$status, $at, $id]);
    }

    /** Give the tenant its directory name in mk-mail's store, once: it never changes afterwards. */
    public function ensureTenantStoreId(int $tenantId): void
    {
        $this->db->execute('UPDATE tenants SET mail_store_id = ? WHERE id = ? AND mail_store_id IS NULL', [MailDirectory::storeId(), $tenantId]);
    }
}
