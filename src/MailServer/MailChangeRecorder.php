<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\Connection;

/**
 * Every change mk-mail caches an answer about records its kind in the change feed (work item #1548, slice S2;
 * docs/MAILSERVER.md, section 1).
 *
 * Each such change is audited, inside the transaction that makes it. So the audit trail calls changed() with the action
 * it just wrote, and this records the feed's rows in that same transaction: the change, its audit event and its feed
 * rows commit or roll back together. One place maps every action, so a new action cannot be forgotten without
 * MailChangeRecorderTest failing: each audit action of the mail services is in ACTIONS (it changes an answer mk-mail
 * caches) or in NOT_CACHED (with the reason it does not).
 *
 * A row names only what changed (MailChanges). A tenant without a mail store id has nothing cached in mk-mail (every
 * answer it caches names one), so it records nothing.
 */
final class MailChangeRecorder
{
    /**
     * The audit actions that change an answer mk-mail caches, with how their rows are found: the target is the audited
     * record, the rule says which kinds it gives.
     */
    public const array ACTIONS = [
        'mailbox.created' => 'mailbox created',
        'mailbox.updated' => 'mailbox updated',
        'mailbox.deleted' => 'mailbox deleted',
        'mailbox.restored' => 'mailbox restored',
        'mailbox.app_password_revoked' => 'mailbox credentials',
        'mailbox.app_passwords_revoked' => 'mailbox credentials',
        // #1550 S6: many mailboxes' quotas in one statement; the tenant's whole drop says it in one row
        'mailbox.default_quota_applied' => 'tenant',
        'shared_mailbox.created' => 'shared created',
        'shared_mailbox.updated' => 'shared updated',
        'shared_mailbox.member_added' => 'sharing',
        'shared_mailbox.member_removed' => 'sharing',
        'shared_mailbox.deleted' => 'shared deleted',
        'shared_mailbox.restored' => 'shared restored',
        'mail_domain.created' => 'domain',
        'mail_domain.updated' => 'domain',
        'mail_domain.deleted' => 'domain',
        'mail_domain.restored' => 'domain',
        'mail_domain.dkim_rotated' => 'dkim',
        'tenant.updated' => 'tenant',
        'tenant.deleted' => 'tenant',
        'tenant.restored' => 'tenant',
        'spam_policy.updated' => 'tenant',
        'spam_policy.virus_changed' => 'tenant',
        'sender_rule.created' => 'sender rule',
        'sender_rule.changed' => 'sender rule',
        'sender_rule.deleted' => 'sender rule',
        // #1754: the platform's list, of no tenant: a row for each mailbox that forwards to the domain
        'forward_domain.created' => self::FORWARD_DOMAIN,
        'forward_domain.deleted' => self::FORWARD_DOMAIN,
    ];

    private const string FORWARD_DOMAIN = 'forward domain';

    /** The audit actions of the mail services that change nothing mk-mail caches, and why. */
    public const array NOT_CACHED = [
        'mailbox.erased' => 'only a deleted mailbox is erased: its deletion was recorded, and mk-mail already answers it as unknown',
        'mailbox.app_password_created' => 'mk-mail never caches a refused login, so a new app password works at its first login',
        'mailbox.sending_paused' => 'the control plane decides the sending pause at each outbound call; mk-mail caches no answer about it',
        'mailbox.sending_resumed' => 'the control plane decides the sending pause at each outbound call; mk-mail caches no answer about it',
        'mailbox.hold_placed' => 'the litigation hold is read by the retention run at each run, not cached',
        'mailbox.hold_updated' => 'the litigation hold is read by the retention run at each run, not cached',
        'mailbox.hold_removed' => 'the litigation hold is read by the retention run at each run, not cached',
        'mailbox.import_cancelled' => 'imports are asked for at each run, not cached',
        'mailbox.import_check_failed' => 'imports are asked for at each run, not cached',
        'mailbox.import_created' => 'imports are asked for at each run, not cached',
        'mailbox.import_failed' => 'imports are asked for at each run, not cached',
        'mailbox.import_finished' => 'imports are asked for at each run, not cached',
        'mailbox.import_signed_in' => 'imports are asked for at each run, not cached',
        'mailbox.linked_account_checked' => 'linked accounts are asked for at each pull, not cached',
        'mailbox.linked_account_created' => 'linked accounts are asked for at each pull, not cached',
        'mailbox.linked_account_paused' => 'linked accounts are asked for at each pull, not cached',
        'mailbox.linked_account_removed' => 'linked accounts are asked for at each pull, not cached',
        'mailbox.linked_account_sign_in_failed' => 'linked accounts are asked for at each pull, not cached',
        'mailbox.linked_account_sign_in_needed' => 'linked accounts are asked for at each pull, not cached',
        'mailbox.linked_account_signed_in' => 'linked accounts are asked for at each pull, not cached',
        'mailbox.linked_account_tested' => 'linked accounts are asked for at each pull, not cached',
        'mailbox.linked_account_updated' => 'linked accounts are asked for at each pull, not cached',
        'mailbox.calendar_copy_rule_created' => 'the rules are stored in mk-mail itself, which made the change',
        'mailbox.calendar_copy_rule_removed' => 'the rules are stored in mk-mail itself, which made the change',
        'mailbox.calendar_imported' => 'the calendar is stored in mk-mail itself, which made the change',
        'mailbox.linked_account_calendar_enabled' => 'linked accounts are asked for at each pull, not cached',
        'mailbox.extension_device_removed' => 'mk-mail made the change itself, when the control plane asked it',
        'mailbox.setup_profile_link_created' => 'a link to a setup profile changes no answer to mk-mail',
        'mailbox.web_signed_in' => 'a browser sign-in changes no answer to mk-mail',
        'mailbox.web_session_became_device' => 'mk-mail asks for each session at its check, so nothing it keeps is stale',
        'mailbox.web_session_ended' => 'mk-mail asks for each session at its check, so nothing it keeps is stale',
        'mailbox.devices_signed_out' => 'mk-mail asks for each session at its check, so nothing it keeps is stale',
        'mailbox.store_erased' => 'mk-mail reported this itself',
        'mailbox.todo_created' => 'the to-dos are stored in mk-mail itself, which made the change',
        'mailbox.todo_updated' => 'the to-dos are stored in mk-mail itself, which made the change',
        'mailbox.todo_completed' => 'the to-dos are stored in mk-mail itself, which made the change',
        'mailbox.todo_reopened' => 'the to-dos are stored in mk-mail itself, which made the change',
        'mailbox.todo_deleted' => 'the to-dos are stored in mk-mail itself, which made the change',
        'mailbox.todo_comment_created' => 'the to-dos are stored in mk-mail itself, which made the change',
        'mailbox.todo_comment_updated' => 'the to-dos are stored in mk-mail itself, which made the change',
        'mailbox.todo_comment_deleted' => 'the to-dos are stored in mk-mail itself, which made the change',
        'shared_mailbox.erased' => 'only a deleted shared mailbox is erased: its deletion was recorded',
        'shared_mailbox.hold_placed' => 'the litigation hold is read by the retention run at each run, not cached',
        'shared_mailbox.hold_updated' => 'the litigation hold is read by the retention run at each run, not cached',
        'shared_mailbox.hold_removed' => 'the litigation hold is read by the retention run at each run, not cached',
        'mail_domain.erased' => 'only a deleted mail domain is erased: its deletion was recorded',
        'mail_domain.checked' => 'the DNS check changes no answer to mk-mail',
        'mail_domain.dns_connect' => 'the DNS set-up changes no answer to mk-mail',
        'mail_domain.dns_status_changed' => 'the DNS status changes no answer to mk-mail',
        'tenant.created' => 'a new tenant has no mail store yet, so nothing of it is cached',
        'tenant.erased' => 'only a deleted tenant is erased: its deletion was recorded',
        'tenant.mail_hold_placed' => 'the litigation hold is read by the retention run at each run, not cached',
        'tenant.mail_hold_updated' => 'the litigation hold is read by the retention run at each run, not cached',
        'tenant.mail_hold_removed' => 'the litigation hold is read by the retention run at each run, not cached',
        'tenant.mail_defaults_changed' => 'the default quota is copied into a mailbox at create, in the control plane; mk-mail never reads it',
        'tenant.retention_purged' =>'the purge changes no answer to mk-mail',
        'tenant.store_erased' => 'mk-mail reported this itself',
        'spam_policy.dmarc_reports_on' => 'DMARC reports are sent by the control plane, not by mk-mail',
        'spam_policy.dmarc_reports_off' => 'DMARC reports are sent by the control plane, not by mk-mail',
        'spam_policy.digest_changed' => 'the digest is sent by the control plane, not by mk-mail',
        'quarantine.released' => 'a release is a call to mk-mail, which made the change itself',
        'quarantine.deleted' => 'a removal is a call to mk-mail, which made the change itself',
    ];

    public function __construct(private readonly Connection $db, private readonly MailChanges $changes)
    {
    }

    /**
     * The audit trail wrote $action about $targetPublicId (of type $targetType) in tenant $tenantId: record the feed
     * rows it calls for, in the same transaction.
     *
     * @param array<string, mixed> $detail
     */
    public function changed(?int $tenantId, string $action, string $targetType, string $targetPublicId, array $detail): void
    {
        $rule = self::ACTIONS[$action] ?? null;
        if ($rule === self::FORWARD_DOMAIN) {
            $rows = $this->forwarding((string) ($detail['domain'] ?? ''));
        } elseif ($rule === null || $tenantId === null) {
            return;
        } else {
            $rows = $this->rows($rule, $tenantId, $targetType, $targetPublicId, $detail);
        }
        if ($rows === []) {
            return;
        }
        $write = function () use ($rows): void {
            $broad = false;
            foreach ($rows as $row) {
                try {
                    $this->changes->record(...$row);
                } catch (\InvalidArgumentException) {
                    // a name the feed cannot carry (one outside its form): the tenant's whole drop says it instead,
                    // so a change never fails for its feed row and mk-mail never keeps the old answer
                    $broad = true;
                }
            }
            if ($broad) {
                $this->changes->record(MailChanges::TENANT_CHANGED, (string) $rows[0][1]);
            }
        };
        // an audit outside a transaction follows a change already committed: its rows go in their own
        $this->db->inTransaction() ? $write() : $this->db->transaction($write);
    }

    /**
     * @param array<string, mixed> $detail
     * @return list<array<int, ?string>>
     */
    private function rows(string $rule, int $tenantId, string $targetType, string $targetPublicId, array $detail): array
    {
        $tenantStore = $this->tenantStore($tenantId);
        if ($tenantStore === null) {
            return [];
        }
        return match ($rule) {
            'mailbox created', 'shared created' => $this->mailbox($tenantId, $tenantStore, $targetPublicId, static function (string $store, string $address) use ($tenantStore, $detail, $rule): array {
                $rows = [[MailChanges::MAILBOX_CREATED, $tenantStore, $store, null, $address]];
                foreach (self::addresses($detail['aliases'] ?? []) as $alias) {
                    $rows[] = [MailChanges::ALIAS_ADDED, $tenantStore, $store, null, $alias];
                }
                if ($rule === 'shared created') {
                    $rows[] = [MailChanges::SHARING_CHANGED, $tenantStore];
                }
                return $rows;
            }),
            'mailbox updated' => $this->mailbox($tenantId, $tenantStore, $targetPublicId, static function (string $store) use ($tenantStore, $detail): array {
                $rows = [];
                if (isset($detail['password'])) {
                    $rows[] = [MailChanges::MAILBOX_CREDENTIALS, $tenantStore, $store];
                }
                if (isset($detail['state']) || isset($detail['protocols'])) {
                    $rows[] = [MailChanges::MAILBOX_ACCESS, $tenantStore, $store];
                }
                if (array_intersect_key($detail, ['quota_bytes' => 1, 'quota_messages' => 1, 'send_limit_hour' => 1, 'send_limit_day' => 1, 'aliases' => 1, 'forward_to' => 1]) !== []) {
                    $rows[] = [MailChanges::MAILBOX_CHANGED, $tenantStore, $store];
                }
                foreach (self::addresses(is_array($detail['aliases'] ?? null) ? ($detail['aliases']['added'] ?? []) : []) as $alias) {
                    $rows[] = [MailChanges::ALIAS_ADDED, $tenantStore, $store, null, $alias];
                }
                return $rows;
            }),
            'shared updated' => $this->mailbox($tenantId, $tenantStore, $targetPublicId, static function (string $store) use ($tenantStore, $detail): array {
                $rows = [];
                if (isset($detail['quota_bytes']) || isset($detail['quota_messages']) || isset($detail['forward_to'])) {
                    $rows[] = [MailChanges::MAILBOX_CHANGED, $tenantStore, $store];
                }
                if (isset($detail['members'])) {
                    $rows[] = [MailChanges::SHARING_CHANGED, $tenantStore];
                }
                return $rows;
            }),
            'mailbox deleted', 'shared deleted' => $this->mailbox($tenantId, $tenantStore, $targetPublicId, static fn (string $store): array => array_merge(
                [[MailChanges::MAILBOX_DELETED, $tenantStore, $store]],
                $rule === 'shared deleted' ? [[MailChanges::SHARING_CHANGED, $tenantStore]] : [],
            )),
            'mailbox restored', 'shared restored' => $this->mailbox($tenantId, $tenantStore, $targetPublicId, static fn (string $store): array => array_merge(
                [[MailChanges::MAILBOX_RESTORED, $tenantStore, $store]],
                $rule === 'shared restored' ? [[MailChanges::SHARING_CHANGED, $tenantStore]] : [],
            )),
            'mailbox credentials' => $this->mailbox($tenantId, $tenantStore, $targetPublicId, static fn (string $store): array => [[MailChanges::MAILBOX_CREDENTIALS, $tenantStore, $store]]),
            'sharing' => [[MailChanges::SHARING_CHANGED, $tenantStore]],
            'domain', 'dkim' => $this->domain($tenantId, $tenantStore, $targetPublicId, $rule === 'dkim' ? MailChanges::DKIM_CHANGED : MailChanges::DOMAIN_CHANGED),
            'tenant' => $this->tenantAndChildren($tenantId, $tenantStore),
            'sender rule' => $this->senderRule($tenantId, $tenantStore, $targetPublicId, $detail),
            default => throw new \LogicException("No feed rule $rule."),
        };
    }

    /**
     * The rows of a change to a mailbox (or a shared mailbox), by its public id; deleted ones included.
     *
     * @param callable(string, string): list<array<int, ?string>> $rows given the mailbox's store id and address
     * @return list<array<int, ?string>>
     */
    private function mailbox(int $tenantId, string $tenantStore, string $publicId, callable $rows): array
    {
        $row = $this->db->row('SELECT store_id, address FROM mailboxes WHERE public_id = ? AND tenant_id = ?', [$publicId, $tenantId]);
        if ($row === null || !self::storeId($row['store_id'] ?? null)) {
            return [];
        }
        return $rows((string) $row['store_id'], strtolower((string) $row['address']));
    }

    /** @return list<array<int, ?string>> */
    private function domain(int $tenantId, string $tenantStore, string $publicId, string $kind): array
    {
        $domain = $this->db->value('SELECT domain FROM mail_domains WHERE public_id = ? AND tenant_id = ?', [$publicId, $tenantId]);
        return is_string($domain) ? [[$kind, $tenantStore, null, strtolower($domain)]] : [];
    }

    /**
     * A change to a tenant: its own row, and one for each child with a mail store, whose answers hang on their
     * parent's (a suspended or deleted parent stops its children's mail and logins too).
     *
     * @return list<array<int, ?string>>
     */
    private function tenantAndChildren(int $tenantId, string $tenantStore): array
    {
        $rows = [[MailChanges::TENANT_CHANGED, $tenantStore]];
        foreach ($this->db->column('SELECT mail_store_id FROM tenants WHERE parent_tenant_id = ? AND mail_store_id IS NOT NULL ORDER BY id', [$tenantId]) as $child) {
            if (self::storeId($child)) {
                $rows[] = [MailChanges::TENANT_CHANGED, (string) $child];
            }
        }
        return $rows;
    }

    /**
     * A sender rule is on a mailbox's list or on the tenant's (detail mailbox: the mailbox's public id, or null).
     * sender_rule.changed does not say which: the rule's row does.
     *
     * @param array<string, mixed> $detail
     * @return list<array<int, ?string>>
     */
    private function senderRule(int $tenantId, string $tenantStore, string $publicId, array $detail): array
    {
        if (array_key_exists('mailbox', $detail)) {
            $mailbox = $detail['mailbox'];
        } else {
            $mailbox = $this->db->value('SELECT m.public_id FROM mail_sender_rules r JOIN mailboxes m ON m.id = r.mailbox_id WHERE r.public_id = ? AND r.tenant_id = ?', [$publicId, $tenantId]);
            if ($mailbox === null && $this->db->value('SELECT 1 FROM mail_sender_rules WHERE public_id = ? AND tenant_id = ?', [$publicId, $tenantId]) === null) {
                return [];
            }
        }
        if (!is_string($mailbox)) {
            return [[MailChanges::TENANT_CHANGED, $tenantStore]];
        }
        return $this->mailbox($tenantId, $tenantStore, $mailbox, static fn (string $store): array => [[MailChanges::MAILBOX_CHANGED, $tenantStore, $store]]);
    }

    /**
     * A domain put on or taken off the list of domains mail may be forwarded to (#1754): the live mailboxes of every
     * tenant that forward there, whose answers gain or lose the address.
     *
     * @return list<array<int, ?string>>
     */
    private function forwarding(string $domain): array
    {
        $rows = [];
        foreach ($this->db->rows(
            'SELECT t.mail_store_id, m.store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id'
            . ' WHERE m.deleted_at IS NULL AND m.forward_to LIKE ? ORDER BY m.id',
            ['%@' . $domain], // a domain name holds no LIKE wildcard
        ) as $r) {
            if (self::storeId($r['mail_store_id']) && self::storeId($r['store_id'])) {
                $rows[] = [MailChanges::MAILBOX_CHANGED, (string) $r['mail_store_id'], (string) $r['store_id']];
            }
        }
        return $rows;
    }

    private function tenantStore(int $tenantId): ?string
    {
        $store = $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenantId]);
        return self::storeId($store) ? (string) $store : null;
    }

    /** @return list<string> the addresses in $list, lower case, each once */
    private static function addresses(mixed $list): array
    {
        if (!is_array($list)) {
            return [];
        }
        return array_values(array_unique(array_map(static fn (string $a): string => strtolower($a), array_filter($list, 'is_string'))));
    }

    private static function storeId(mixed $id): bool
    {
        return is_string($id) && preg_match('/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/', $id) === 1;
    }
}
