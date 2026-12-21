<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * "Apply the default to mailboxes without a quota" (#1550 S6, mailboxes.apply_default_quota and its preview).
 *
 * The tenant's default quota is copied at create only (decision Q3), so setting it limits no mailbox that exists. This
 * is the deliberate way to do that: every live mailbox and shared mailbox of the tenant without a quota of its own gets
 * the default, key by key, as at create (a mailbox with a byte quota and none on messages gets the default's messages
 * only). A mailbox with its own quota keeps it.
 *
 * The preview counts exactly the mailboxes the action changes, by the same condition, and lists those already over
 * the new quota (from mk-mail's figures, #945): they keep their mail, and new mail for them waits until room is made.
 * The action changes them in one statement, is audited once with the count (mailbox.default_quota_applied, target the
 * tenant), and puts one tenant.changed in the change feed (#1548), so mk-mail drops its cached answers at its next poll.
 */
final class DefaultQuotaApply
{
    /** The mailboxes over the new quota named in a preview; over_count has them all. */
    public const int OVER_LISTED = 50;
    /** The mailboxes whose use the preview asks mk-mail for (MailboxUsage::MAX a call); beyond them use_known is false. */
    public const int USAGE_ASKED = 2000;

    public function __construct(
        private readonly Connection $db,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
        private readonly ?MailboxUsage $usage = null,
    ) {
    }

    /**
     * What applying the default would change: the count, and the mailboxes already over it.
     *
     * @return array<string, mixed>
     */
    public function preview(Actor $actor, string $tenantPublicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId);
        $quota = self::defaultOf($tenant);
        $rows = $this->db->rows(
            'SELECT id, public_id, address, kind, quota_bytes, quota_messages FROM mailboxes WHERE tenant_id = ? AND deleted_at IS NULL AND (' . self::without($quota) . ') ORDER BY address',
            [$tenant->id],
        );
        $used = [];
        $asked = array_slice(array_map(static fn (array $r): int => (int) $r['id'], $rows), 0, self::USAGE_ASKED);
        if ($this->usage !== null) {
            foreach (array_chunk($asked, MailboxUsage::MAX) as $chunk) {
                $used += $this->usage->of($tenant->id, $chunk);
            }
        }
        $over = [];
        foreach ($rows as $row) {
            $u = $used[(int) $row['id']] ?? null;
            if ($u === null) {
                continue;
            }
            $bytes = self::unset($row['quota_bytes']) ? $quota['bytes'] : null;
            $messages = self::unset($row['quota_messages']) ? $quota['messages'] : null;
            if (($bytes !== null && $u['bytes'] > $bytes) || ($messages !== null && $u['messages'] > $messages)) {
                $over[] = ['id' => (string) $row['public_id'], 'address' => (string) $row['address'], 'shared' => $row['kind'] === 'shared', 'usage' => $u];
            }
        }
        return [
            'object' => 'default_quota_preview',
            'quota' => $quota,
            'mailboxes' => count($rows),
            'over_count' => count($over),
            'over' => array_slice($over, 0, self::OVER_LISTED),
            // whether the over list is complete: mk-mail answered for every mailbox that would change
            'usage_known' => count($rows) === 0 || count($used) === count($rows),
        ];
    }

    /**
     * Give every live mailbox without a quota of its own the tenant's default, key by key.
     *
     * @return array{object: string, quota: array{bytes: ?int, messages: ?int}, mailboxes: int}
     */
    public function apply(Actor $actor, string $tenantPublicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId);
        return $this->db->transaction(function () use ($actor, $tenant): array {
            $current = $this->tenants->lock($tenant->id) ?? throw Failure::notFound('tenant');
            if ($current->isInactive()) {
                throw Failure::conflict('deleted', 'This tenant is deleted. Restore it before changing its mailboxes.');
            }
            $quota = self::defaultOf($current);
            $set = [];
            $params = [];
            foreach (['bytes' => 'quota_bytes', 'messages' => 'quota_messages'] as $key => $column) {
                if ($quota[$key] !== null) {
                    // left to right: each CASE reads its own column only, so the order of the two does not matter
                    $set[] = "$column = CASE WHEN $column IS NULL OR $column = 0 THEN ? ELSE $column END";
                    $params[] = $quota[$key];
                }
            }
            $changed = $this->db->execute(
                'UPDATE mailboxes SET ' . implode(', ', $set) . ', version = version + 1, updated_at = ? WHERE tenant_id = ? AND deleted_at IS NULL AND (' . self::without($quota) . ')',
                [...$params, $this->db->now(), $current->id],
            );
            if ($changed > 0) {
                $this->audit->record($actor, $current->id, 'mailbox.default_quota_applied', 'tenant', $current->publicId, ['quota' => $quota, 'mailboxes' => $changed]);
            }
            return ['object' => 'default_quota_applied', 'quota' => $quota, 'mailboxes' => $changed];
        });
    }

    /**
     * The tenant's default, which must be set (409 no_default_quota otherwise).
     *
     * @return array{bytes: ?int, messages: ?int}
     */
    private static function defaultOf(Tenant $tenant): array
    {
        $quota = [
            'bytes' => $tenant->mailDefaultQuotaBytes !== null && $tenant->mailDefaultQuotaBytes > 0 ? $tenant->mailDefaultQuotaBytes : null,
            'messages' => $tenant->mailDefaultQuotaMessages !== null && $tenant->mailDefaultQuotaMessages > 0 ? $tenant->mailDefaultQuotaMessages : null,
        ];
        if ($quota['bytes'] === null && $quota['messages'] === null) {
            throw Failure::conflict('no_default_quota', 'This tenant has no default quota. Set one under Mail defaults first.');
        }
        return $quota;
    }

    /**
     * The SQL condition of a mailbox the default changes: a key the default sets that the mailbox has no quota on.
     *
     * @param array{bytes: ?int, messages: ?int} $quota
     */
    private static function without(array $quota): string
    {
        $or = [];
        if ($quota['bytes'] !== null) {
            $or[] = '(quota_bytes IS NULL OR quota_bytes = 0)';
        }
        if ($quota['messages'] !== null) {
            $or[] = '(quota_messages IS NULL OR quota_messages = 0)';
        }
        return implode(' OR ', $or);
    }

    private static function unset(mixed $value): bool
    {
        return $value === null || (int) $value === 0;
    }

    /** The tenant in the path, if the actor reaches it (404 otherwise), with mailboxes:write there (403). */
    private function tenant(Actor $actor, string $tenantPublicId): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, Scope::MAILBOXES_WRITE, $tenant->id);
        return $tenant;
    }
}
