<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Db\ListQuery;
use Mailkern\Db\Page;
use Mailkern\Deletion\ConfirmTokens;
use Mailkern\Deletion\DeletionPlan;
use Mailkern\Deletion\NotDeleted;
use Mailkern\Kernel\Failure;
use Mailkern\Retention\LitigationHold;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * The shared mailboxes of a tenant and their members, as a resource (M8.2b, docs/MAILSERVER.md section 7): create,
 * read, list, update (quota, members, the address it forwards to), add and remove one member, soft delete, restore and hard delete.
 *
 * A shared mailbox is an address in one of the tenant's mail domains that receives mail like any mailbox but never
 * logs in. Its members are mailboxes of the same tenant that log in; each reaches its folders over IMAP with every
 * right but changing the rights (mk-mail's internal/acl, asked through /internal/v1/stores/{store}/principals). mk-mail
 * keeps that answer for 60 seconds, so a change of members, or a deleted mailbox, takes effect within a minute.
 *
 * The rights a person gives on single folders of their own mailbox (IMAP SETACL, JMAP shareWith) are kept by mk-mail
 * in the mailbox, not here.
 */
final class SharedMailboxService
{
    public function __construct(
        private readonly Connection $db,
        private readonly SharedMailboxRepository $shared,
        private readonly MailboxRepository $mailboxes,
        private readonly MailDomainRepository $domains,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
        private readonly ConfirmTokens $tokens,
        /** The erasure of an erased shared mailbox's mail from mk-mail's store (#1546, #1571). */
        private readonly ?MailStoreErasures $erasures = null,
    ) {
    }

    /** @param array<string, mixed> $input */
    public function create(Actor $actor, string $tenantPublicId, array $input): SharedMailboxRecord
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_WRITE);
        $clean = MailRules::forSharedMailboxCreate($input);
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore it before adding shared mailboxes.');
        }
        return $this->db->transaction(function () use ($actor, $tenant, $clean): SharedMailboxRecord {
            $domain = $this->domains->liveByName($tenant->id, $clean['domain'])
                ?? throw Failure::field('/address', 'not_a_mail_domain', "{$clean['domain']} is not one of this tenant's mail domains. Add it as a mail domain first.");
            if ($this->mailboxes->liveAddressTaken($clean['address'])) {
                throw Failure::conflict('address_taken', "{$clean['address']} is already a mailbox.");
            }
            if ($this->mailboxes->aliasTaken($clean['address'])) {
                throw Failure::conflict('address_taken', "{$clean['address']} is already an alias of a mailbox.");
            }
            $members = $this->resolveMembers($tenant, $clean['members'] ?? []);
            $quota = TenantQuota::atCreate($tenant, $clean); // #1550: the tenant's default when none is given
            $forwardTo = $clean['forward_to'] ?? null; // #1754
            if ($forwardTo !== null) {
                ForwardDomainService::refuse($this->db, $tenant->id, $forwardTo);
            }
            $created = $this->shared->create([
                'mail_domain_id' => $domain->id,
                'local_part' => $clean['local_part'],
                'address' => $clean['address'],
                'kind' => 'shared',
                'store_id' => MailDirectory::storeId(),
                'password_hash' => '!', // no password matches it; a shared mailbox never logs in
                'quota_bytes' => $quota['quota_bytes'],
                'quota_messages' => $quota['quota_messages'],
                'forward_to' => $forwardTo,
                'protocols' => '',
                'state' => 'active',
                'password_changed_at' => $this->db->now(),
            ], $actor, $tenant->id);
            if ($members !== []) {
                $this->shared->replaceMembers($tenant->id, $created->id, $members, $actor->labelIn($tenant->id));
                $created = $this->shared->lock($created->id) ?? throw Failure::notFound('shared mailbox');
            }
            $this->audit->record($actor, $tenant->id, 'shared_mailbox.created', 'shared_mailbox', $created->publicId, [
                'address' => $created->address,
                'members' => $created->members,
                'quota' => ['bytes' => $created->quotaBytes, 'messages' => $created->quotaMessages],
            ] + ($forwardTo === null ? [] : ['forward_to' => $forwardTo]));
            return $created;
        });
    }

    public function get(Actor $actor, string $tenantPublicId, string $publicId): SharedMailboxRecord
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_READ);
        return $this->shared->find($publicId, $tenant->id) ?? throw Failure::notFound('shared mailbox');
    }

    /** @return Page<SharedMailboxRecord> */
    public function list(Actor $actor, string $tenantPublicId, ListQuery $query): Page
    {
        return $this->shared->list($query, $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_READ)->id);
    }

    /** @param array<string, mixed> $input */
    public function update(Actor $actor, string $tenantPublicId, string $publicId, ?int $version, array $input): SharedMailboxRecord
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_WRITE);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag) so a concurrent change is not overwritten.');
        }
        $found = $this->shared->find($publicId, $tenant->id) ?? throw Failure::notFound('shared mailbox');
        $clean = MailRules::forSharedMailboxUpdate($input);
        TenantQuota::refuseAboveCap($tenant, $clean['quota_bytes'] ?? null, $clean['quota_messages'] ?? null); // #1550
        return $this->db->transaction(function () use ($actor, $tenant, $found, $version, $clean): SharedMailboxRecord {
            $current = $this->live($found->id);
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The shared mailbox changed since version $version; it is at version {$current->version}. Load it again.");
            }
            $set = [];
            $detail = [];
            foreach (['quota_bytes' => $current->quotaBytes, 'quota_messages' => $current->quotaMessages, 'forward_to' => $current->forwardTo] as $column => $was) {
                if (array_key_exists($column, $clean) && $clean[$column] !== $was) {
                    $set[$column] = $clean[$column];
                    $detail[$column] = ['from' => $was, 'to' => $clean[$column]];
                }
            }
            if (isset($set['forward_to'])) {
                // #1754: only a new address is checked, so an edit of something else passes while its domain is off the list
                ForwardDomainService::refuse($this->db, $tenant->id, $set['forward_to']);
            }
            if (isset($clean['members'])) {
                $changed = $this->shared->replaceMembers($tenant->id, $current->id, $this->resolveMembers($tenant, $clean['members']), $actor->labelIn($tenant->id));
                if ($changed['added'] !== [] || $changed['removed'] !== []) {
                    $detail['members'] = $changed;
                }
            }
            $held = false;
            // M8.3: the litigation hold, with its own audit event (shared_mailbox.hold_placed, .hold_updated, .hold_removed)
            if (isset($clean['litigation_hold'])) {
                // #969: lifted only from a level above whoever placed it, with the address typed in
                $hold = LitigationHold::change($clean['litigation_hold'], $current->holdAt, $current->holdReason, $current->holdByLevel, 'hold', $this->db->now(), $actor->labelIn($tenant->id), LitigationHold::level($actor, $tenant->id), $tenant->isChild(), $current->address);
                if ($hold !== null) {
                    $set += $hold['set'];
                    $held = true;
                    $this->audit->record($actor, $tenant->id, 'shared_mailbox.' . $hold['action'], 'shared_mailbox', $current->publicId, ['address' => $current->address] + $hold['detail']);
                }
            }
            if ($set !== [] || isset($detail['members'])) {
                // members live in their own table; the version still moves, so an edit made from the old list fails
                $this->shared->update($current->id, $version, $set) || throw Failure::preconditionFailed('The shared mailbox changed while you saved. Load it again.');
                if ($detail !== [] || !$held) {
                    $this->audit->record($actor, $tenant->id, 'shared_mailbox.updated', 'shared_mailbox', $current->publicId, $detail);
                }
            }
            return $this->shared->lock($current->id) ?? throw Failure::notFound('shared mailbox');
        });
    }

    /**
     * Make one mailbox a member: $member is its address or its id. Already one is not an error, and changes nothing.
     */
    public function addMember(Actor $actor, string $tenantPublicId, string $publicId, string $member): SharedMailboxRecord
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_WRITE);
        $found = $this->shared->find($publicId, $tenant->id) ?? throw Failure::notFound('shared mailbox');
        return $this->db->transaction(function () use ($actor, $tenant, $found, $member): SharedMailboxRecord {
            $current = $this->live($found->id);
            [$id, $address] = $this->member($tenant, $member, '/mailbox');
            if (in_array($address, $current->members, true)) {
                return $current;
            }
            if (count($current->members) >= MailRules::MAX_MEMBERS) {
                throw Failure::conflict('limit_reached', 'A shared mailbox has at most ' . number_format(MailRules::MAX_MEMBERS) . ' members. Remove one first.');
            }
            $members = $this->shared->liveUserIds($tenant->id, $current->members) + [$address => $id];
            $this->shared->replaceMembers($tenant->id, $current->id, $members, $actor->labelIn($tenant->id));
            $this->shared->update($current->id, $current->version, []) || throw Failure::preconditionFailed('The shared mailbox changed while you saved. Load it again.');
            $this->audit->record($actor, $tenant->id, 'shared_mailbox.member_added', 'shared_mailbox', $current->publicId, ['member' => $address]);
            return $this->shared->lock($current->id) ?? throw Failure::notFound('shared mailbox');
        });
    }

    /** Take one mailbox off the members: $member is its address or its id. 404 when it is not a member. */
    public function removeMember(Actor $actor, string $tenantPublicId, string $publicId, string $member): SharedMailboxRecord
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_WRITE);
        $found = $this->shared->find($publicId, $tenant->id) ?? throw Failure::notFound('shared mailbox');
        return $this->db->transaction(function () use ($actor, $tenant, $found, $member): SharedMailboxRecord {
            $current = $this->live($found->id);
            $address = str_contains($member, '@') ? strtolower(trim($member)) : ($this->shared->liveUserByPublicId($tenant->id, $member)[1] ?? '');
            if (!in_array($address, $current->members, true)) {
                throw Failure::notFound('member of this shared mailbox');
            }
            $members = $this->shared->liveUserIds($tenant->id, array_values(array_diff($current->members, [$address])));
            $this->shared->replaceMembers($tenant->id, $current->id, $members, $actor->labelIn($tenant->id));
            $this->shared->update($current->id, $current->version, []) || throw Failure::preconditionFailed('The shared mailbox changed while you saved. Load it again.');
            $this->audit->record($actor, $tenant->id, 'shared_mailbox.member_removed', 'shared_mailbox', $current->publicId, ['member' => $address]);
            return $this->shared->lock($current->id) ?? throw Failure::notFound('shared mailbox');
        });
    }

    public function delete(Actor $actor, string $tenantPublicId, string $publicId): SharedMailboxRecord
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): SharedMailboxRecord {
            $shared = $this->shared->find($publicId, $tenant->id) ?? throw Failure::notFound('shared mailbox');
            if ($shared->isDeleted()) {
                return $shared;
            }
            $this->shared->softDelete($shared->id, $actor);
            $this->audit->record($actor, $tenant->id, 'shared_mailbox.deleted', 'shared_mailbox', $shared->publicId, ['address' => $shared->address]);
            return $this->shared->find($publicId, $tenant->id) ?? throw Failure::notFound('shared mailbox');
        });
    }

    public function restore(Actor $actor, string $tenantPublicId, string $publicId): SharedMailboxRecord
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): SharedMailboxRecord {
            $found = $this->shared->find($publicId, $tenant->id) ?? throw Failure::notFound('shared mailbox');
            $shared = $this->shared->lock($found->id) ?? throw Failure::notFound('shared mailbox');
            if (!$shared->isDeleted()) {
                throw Failure::conflict('not_deleted', 'This shared mailbox is not deleted.');
            }
            if ($tenant->isInactive()) {
                throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore the tenant first.');
            }
            if ($shared->mailDomainDeletedAt !== null) {
                throw Failure::conflict('parent_deleted', 'The mail domain of this shared mailbox is deleted. Restore it first.');
            }
            if ($this->mailboxes->liveAddressTaken($shared->address, $shared->id)) {
                throw Failure::conflict('restore_conflict', "{$shared->address} is a mailbox again since this one was deleted. Delete that one first.");
            }
            if ($this->mailboxes->aliasTaken($shared->address)) {
                throw Failure::conflict('restore_conflict', "{$shared->address} is an alias of a mailbox since this one was deleted. Remove that alias first.");
            }
            $this->shared->restore($shared->id);
            $this->audit->record($actor, $tenant->id, 'shared_mailbox.restored', 'shared_mailbox', $shared->publicId, ['address' => $shared->address]);
            return $this->shared->find($publicId, $tenant->id) ?? throw Failure::notFound('shared mailbox');
        });
    }

    /** @return array<string, mixed> */
    public function previewHardDelete(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_DELETE);
        $shared = $this->shared->find($publicId, $tenant->id) ?? throw Failure::notFound('shared mailbox');
        NotDeleted::refuse($shared->isDeleted(), 'shared mailbox');
        $plan = $this->plan($shared);
        return $plan->toApi() + ($plan->isBlocked() ? ['confirm_token' => null, 'expires_at' => null] : $this->tokens->issue($actor, $plan));
    }

    public function hardDelete(Actor $actor, string $tenantPublicId, string $publicId, ?string $token): void
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_DELETE);
        $this->db->transaction(function () use ($actor, $tenant, $publicId, $token): void {
            $found = $this->shared->find($publicId, $tenant->id) ?? throw Failure::notFound('shared mailbox');
            $shared = $this->shared->lock($found->id) ?? throw Failure::notFound('shared mailbox');
            NotDeleted::refuse($shared->isDeleted(), 'shared mailbox');
            $plan = $this->plan($shared);
            if ($plan->isBlocked()) {
                throw Failure::conflict('blocked', 'Something still depends on this shared mailbox.', ['blocked_by' => $plan->blockers()]);
            }
            $this->tokens->consume($token, $actor, $plan);
            $this->erasures?->forMailbox($tenant->id, $shared->id); // its store ids, before the row goes (#1571)
            $this->shared->hardDelete($shared->id);
            $this->audit->record($actor, $tenant->id, 'shared_mailbox.erased', 'shared_mailbox', $shared->publicId, ['address' => $shared->address] + $plan->toApi());
        });
    }

    /** What erasing the shared mailbox does: the row and its member rows go; the stored messages wait for the mail server. */
    public function plan(SharedMailboxRecord $shared): DeletionPlan
    {
        $plan = (new DeletionPlan('shared_mailbox', $shared->publicId, $shared->address))
            // M8.3: mail under a litigation hold is never erased; the hold is lifted first, by a person, on purpose
            ->blockIf($shared->holdAt !== null, 'litigation_hold', 1, 'A litigation hold on this shared mailbox; lift it first')
            ->blockIf($this->db->value('SELECT mail_hold_at FROM tenants WHERE id = ?', [$shared->tenantId]) !== null, 'litigation_hold', 1, "A litigation hold on every mailbox of this shared mailbox's tenant")
            ->cascade('mail_store', 1, "The shared mailbox's messages, held mail, settings, calendars and contacts are erased from the mail server within minutes; backups keep them until they rotate (14 days)");
        $members = $this->shared->memberRows($shared->id);
        if ($members > 0) {
            $plan->cascade('mailbox_member', $members, 'Who is a member of it; the member mailboxes themselves stay');
        }
        $this->domains->addCatchAllTo($plan, $shared->id); // #1704
        return $plan;
    }

    /** The shared mailbox locked, refused when deleted. */
    private function live(int $id): SharedMailboxRecord
    {
        $current = $this->shared->lock($id) ?? throw Failure::notFound('shared mailbox');
        if ($current->isDeleted()) {
            throw Failure::conflict('deleted', 'This shared mailbox is deleted. Restore it before editing it.');
        }
        return $current;
    }

    /**
     * The members as address => row id: each a live mailbox of the tenant that logs in.
     *
     * @param list<string> $addresses
     * @return array<string, int>
     */
    private function resolveMembers(Tenant $tenant, array $addresses): array
    {
        $found = $this->shared->liveUserIds($tenant->id, $addresses);
        foreach ($addresses as $i => $address) {
            if (!isset($found[$address])) {
                throw Failure::field("/members/$i", 'not_a_mailbox', "$address is not a mailbox of this tenant that logs in. Members are the tenant's own mailboxes, not shared ones.");
            }
        }
        return $found;
    }

    /**
     * One member by address or id: [row id, address].
     *
     * @return array{0: int, 1: string}
     */
    private function member(Tenant $tenant, string $member, string $pointer): array
    {
        $member = trim($member);
        if (str_contains($member, '@')) {
            $address = MailRules::address($member) ?? throw Failure::field($pointer, 'format', 'A member is the address or the id of a mailbox.');
            $id = $this->shared->liveUserIds($tenant->id, [$address])[$address] ?? null;
            return $id !== null ? [$id, $address]
                : throw Failure::field($pointer, 'not_a_mailbox', "$address is not a mailbox of this tenant that logs in. Members are the tenant's own mailboxes, not shared ones.");
        }
        return $this->shared->liveUserByPublicId($tenant->id, $member)
            ?? throw Failure::field($pointer, 'not_a_mailbox', 'There is no mailbox of this tenant that logs in with this id.');
    }

    /** The tenant in the path, if the actor reaches it (404 otherwise), and the scope there (403). */
    private function tenant(Actor $actor, string $tenantPublicId, string $scope): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        return $tenant;
    }
}
