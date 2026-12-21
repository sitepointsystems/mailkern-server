<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\ResourceRepository;
use Mailkern\Deletion\DeletionPlan;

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
            . ' (SELECT COUNT(*) FROM mailboxes m WHERE m.mail_domain_id = d.id AND m.deleted_at IS NOT NULL) AS deleted_mailboxes,'
            . ' c.public_id AS catch_all_public_id, c.address AS catch_all_address'
            . ' FROM mail_domains d LEFT JOIN mailboxes c ON c.id = d.catch_all_mailbox_id) AS src';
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

    /**
     * The row id of the tenant's live mailbox with this public id, shared ones included, in one of its live mail domains
     * (#1704, the target of a catch-all), or null. Share-locked, so it is not erased before the domain names it.
     */
    public function liveMailboxId(int $tenantId, string $mailboxPublicId): ?int
    {
        $id = $this->db->value(
            'SELECT m.id FROM mailboxes m JOIN mail_domains d ON d.id = m.mail_domain_id'
            . ' WHERE m.public_id = ? AND m.tenant_id = ? AND m.deleted_at IS NULL AND d.deleted_at IS NULL LOCK IN SHARE MODE',
            [$mailboxPublicId, $tenantId],
        );
        return $id === null ? null : (int) $id;
    }

    /** What erasing a mailbox does to the domains it is the catch-all of (#1704): their setting goes with it. */
    public function addCatchAllTo(DeletionPlan $plan, int $mailboxId): void
    {
        $domains = array_map('strval', $this->db->column('SELECT domain FROM mail_domains WHERE catch_all_mailbox_id = ? ORDER BY domain', [$mailboxId]));
        if ($domains !== []) {
            $plan->cascade('catch_all', count($domains), 'This mailbox is the catch-all of ' . implode(', ', $domains) . '; mail to unknown addresses there is refused from then on');
        }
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
