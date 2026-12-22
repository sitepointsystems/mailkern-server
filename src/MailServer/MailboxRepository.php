<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\ResourceRepository;

/**
 * The mailboxes of a tenant that log in (kind 'user'); shared mailboxes are SharedMailboxRepository's (M8.2b). Reads
 * never select the password hash or the store id: the source names the columns the record shows.
 *
 * @extends ResourceRepository<MailboxRecord>
 */
final class MailboxRepository extends ResourceRepository
{
    protected function table(): string
    {
        return 'mailboxes';
    }

    protected function prefix(): string
    {
        return MailDirectory::MAILBOX_PREFIX;
    }

    protected function tenantScoped(): bool
    {
        return true;
    }

    protected function searchColumns(): array
    {
        return ['address', 'public_id'];
    }

    protected function source(): string
    {
        return '(SELECT m.id, m.public_id, m.tenant_id, m.mail_domain_id, m.address, m.quota_bytes, m.quota_messages, m.forward_to, m.protocols,'
            . ' m.state, m.send_limit_hour, m.send_limit_day, m.sending_paused_at, m.sending_paused_reason, m.hold_at, m.hold_reason, m.hold_by_label, m.hold_by_level, m.password_changed_at, m.version, m.created_at, m.created_by_label, m.updated_at, m.deleted_at, m.deleted_by_label,'
            . ' d.public_id AS mail_domain_public_id, d.deleted_at AS mail_domain_deleted_at,'
            . " (SELECT GROUP_CONCAT(a.address ORDER BY a.address SEPARATOR ',') FROM mail_aliases a WHERE a.mailbox_id = m.id) AS aliases"
            . " FROM mailboxes m JOIN mail_domains d ON d.id = m.mail_domain_id WHERE m.kind = 'user') AS src";
    }

    protected function hydrate(array $row): object
    {
        return MailboxRecord::fromRow($row);
    }

    /** Whether a live mailbox at this address exists in any tenant, other than $exceptId. */
    public function liveAddressTaken(string $address, int $exceptId = 0): bool
    {
        return $this->db->value('SELECT id FROM mailboxes WHERE live_address = ? AND id <> ?', [$address, $exceptId]) !== null;
    }

    /** Whether an alias at this address exists in any tenant (aliases of deleted mailboxes too), other than the mailbox $exceptMailboxId's. */
    public function aliasTaken(string $address, int $exceptMailboxId = 0): bool
    {
        return $this->db->value('SELECT id FROM mail_aliases WHERE address = ? AND mailbox_id <> ?', [$address, $exceptMailboxId]) !== null;
    }

    /**
     * Make the mailbox's aliases exactly $aliases, each in the given mail domain.
     *
     * @param array<string, int> $aliases address => mail domain id
     * @return array{added: list<string>, removed: list<string>}
     */
    public function replaceAliases(int $tenantId, int $mailboxId, array $aliases): array
    {
        $current = array_map('strval', $this->db->column('SELECT address FROM mail_aliases WHERE mailbox_id = ? ORDER BY address', [$mailboxId]));
        $removed = array_values(array_diff($current, array_keys($aliases)));
        $added = array_values(array_diff(array_keys($aliases), $current));
        foreach ($removed as $address) {
            $this->db->execute('DELETE FROM mail_aliases WHERE mailbox_id = ? AND address = ?', [$mailboxId, $address]);
        }
        $now = $this->db->now();
        foreach ($added as $address) {
            $this->db->insert('mail_aliases', ['tenant_id' => $tenantId, 'mailbox_id' => $mailboxId, 'mail_domain_id' => $aliases[$address], 'address' => $address, 'created_at' => $now]);
        }
        sort($added);
        return ['added' => $added, 'removed' => $removed];
    }

    /** The tenant's live mailbox at this address, or null. */
    public function liveByAddress(int $tenantId, string $address): ?MailboxRecord
    {
        $row = $this->db->row("SELECT * FROM {$this->source()} WHERE tenant_id = ? AND address = ? AND deleted_at IS NULL", [$tenantId, strtolower($address)]);
        return $row === null ? null : MailboxRecord::fromRow($row);
    }
}
