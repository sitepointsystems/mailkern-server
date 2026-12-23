<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\ResourceRepository;

/**
 * The shared mailboxes of a tenant (M8.2b): the rows of mailboxes with kind 'shared', and their members in
 * mailbox_members. A member is a mailbox of the same tenant that logs in (kind 'user'); while it is deleted it is not
 * shown and mk-mail does not count it, and its row stays, so restoring it makes it a member again.
 *
 * @extends ResourceRepository<SharedMailboxRecord>
 */
final class SharedMailboxRepository extends ResourceRepository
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
        return '(SELECT m.id, m.public_id, m.tenant_id, m.mail_domain_id, m.address, m.quota_bytes, m.quota_messages, m.forward_to, m.hold_at, m.hold_reason, m.hold_by_label, m.hold_by_level,'
            . ' m.version, m.created_at, m.created_by_label, m.updated_at, m.deleted_at, m.deleted_by_label,'
            . ' d.public_id AS mail_domain_public_id, d.deleted_at AS mail_domain_deleted_at'
            . " FROM mailboxes m JOIN mail_domains d ON d.id = m.mail_domain_id WHERE m.kind = 'shared') AS src";
    }

    protected function hydrate(array $row): object
    {
        return SharedMailboxRecord::fromRow($row, $this->liveMembers((int) $row['id']));
    }

    /**
     * The live members' addresses, sorted.
     *
     * @return list<string>
     */
    public function liveMembers(int $sharedId): array
    {
        return array_map('strval', $this->db->column(
            'SELECT u.address FROM mailbox_members mm JOIN mailboxes u ON u.id = mm.member_id'
            . " WHERE mm.mailbox_id = ? AND u.kind = 'user' AND u.deleted_at IS NULL ORDER BY u.address",
            [$sharedId],
        ));
    }

    /**
     * The live mailboxes of the tenant that log in, at these addresses: address => row id. An address that is none is
     * left out.
     *
     * @param list<string> $addresses
     * @return array<string, int>
     */
    public function liveUserIds(int $tenantId, array $addresses): array
    {
        if ($addresses === []) {
            return [];
        }
        $rows = $this->db->rows(
            "SELECT id, address FROM mailboxes WHERE tenant_id = ? AND kind = 'user' AND deleted_at IS NULL AND address IN ("
            . implode(',', array_fill(0, count($addresses), '?')) . ')',
            array_merge([$tenantId], $addresses),
        );
        $out = [];
        foreach ($rows as $r) {
            $out[(string) $r['address']] = (int) $r['id'];
        }
        return $out;
    }

    /** The live mailbox of the tenant that logs in, with this public id, as [id, address]; null when none. */
    public function liveUserByPublicId(int $tenantId, string $publicId): ?array
    {
        $row = $this->db->row("SELECT id, address FROM mailboxes WHERE tenant_id = ? AND public_id = ? AND kind = 'user' AND deleted_at IS NULL", [$tenantId, $publicId]);
        return $row === null ? null : [(int) $row['id'], (string) $row['address']];
    }

    /**
     * Make the live members exactly $members (address => row id); the rows of deleted members stay.
     *
     * @param array<string, int> $members
     * @return array{added: list<string>, removed: list<string>}
     */
    public function replaceMembers(int $tenantId, int $sharedId, array $members, string $label): array
    {
        $current = [];
        foreach ($this->db->rows(
            "SELECT u.id, u.address FROM mailbox_members mm JOIN mailboxes u ON u.id = mm.member_id WHERE mm.mailbox_id = ? AND u.kind = 'user' AND u.deleted_at IS NULL",
            [$sharedId],
        ) as $r) {
            $current[(string) $r['address']] = (int) $r['id'];
        }
        $removed = array_values(array_diff(array_keys($current), array_keys($members)));
        $added = array_values(array_diff(array_keys($members), array_keys($current)));
        foreach ($removed as $address) {
            $this->db->execute('DELETE FROM mailbox_members WHERE mailbox_id = ? AND member_id = ?', [$sharedId, $current[$address]]);
        }
        $now = $this->db->now();
        foreach ($added as $address) {
            $this->db->insert('mailbox_members', ['tenant_id' => $tenantId, 'mailbox_id' => $sharedId, 'member_id' => $members[$address], 'created_at' => $now, 'created_by_label' => $label]);
        }
        sort($added);
        sort($removed);
        return ['added' => $added, 'removed' => $removed];
    }

    /** How many member rows the shared mailbox has, deleted members' too. */
    public function memberRows(int $sharedId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM mailbox_members WHERE mailbox_id = ?', [$sharedId]);
    }
}
