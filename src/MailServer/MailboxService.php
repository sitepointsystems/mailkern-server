<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Db\ListQuery;
use Mailkern\Db\Page;
use Mailkern\Deletion\ActorReferences;
use Mailkern\Deletion\ConfirmTokens;
use Mailkern\Deletion\DeletionPlan;
use Mailkern\Deletion\NotDeleted;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Time;
use Mailkern\MailServer\Import\MailboxImportRepository;
use Mailkern\MailServer\Linked\LinkedAccountRepository;
use Mailkern\Retention\LitigationHold;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * The mailboxes of a tenant, as a resource (docs/MAILSERVER.md section 1, M1.15): create, read, list, update
 * (password, quota, protocols, paused, send limits, paused for sending), soft delete, restore and hard delete.
 *
 * A password is taken, hashed with Argon2id and forgotten: it is never stored, returned, logged or audited (the audit
 * says only that it changed). A live address is unique across tenants. mk-mail sees a change when its cache entry
 * expires: a mailbox within 60 s, a right login within 5 minutes (the change feed comes later).
 *
 * Delete rules: soft delete stops logins and delivery to the address (mk-mail refuses it as unknown) and keeps the
 * messages; restore brings it back while the address is free and its domain live. Hard delete erases the row and, in
 * the same transaction, writes the erasure of its store ids (MailStoreErasures, #1546): mk-mail then erases its
 * messages, held mail, settings, calendars and contacts within minutes. Store ids are never reused.
 */
final class MailboxService
{
    public function __construct(
        private readonly Connection $db,
        private readonly MailboxRepository $mailboxes,
        private readonly MailDomainRepository $domains,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
        private readonly ConfirmTokens $tokens,
        private readonly ActorReferences $references,
        private readonly SendLimits $limits,
        private readonly MailTrace $trace,
        /** The mail server's extensions (#1427 S4): which extension protocols a mailbox can be allowed here. */
        private readonly ?Extensions\MailServerExtensions $extensions = null,
        /** The erasure of an erased mailbox's mail from mk-mail's store (#1546, #1571), written with the hard delete. */
        private readonly ?MailStoreErasures $erasures = null,
    ) {
    }

    /**
     * The protocols a mailbox can be allowed here: the core's and those of the mail server's extensions. Without an
     * extension, its protocol is refused in protocols and left out of every answer; a mailbox that had it keeps it in
     * its row, so it is on again once the extension is back.
     *
     * @return list<string>
     */
    public function offeredProtocols(): array
    {
        return $this->extensions?->mailboxProtocols() ?? Mailbox::PROTOCOLS;
    }

    /** @param array<string, mixed> $input */
    public function create(Actor $actor, string $tenantPublicId, array $input): MailboxRecord
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_WRITE);
        $clean = MailRules::forMailboxCreate($input, $tenant->name, $this->offeredProtocols());
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore it before adding mailboxes.');
        }
        $hash = password_hash($clean['password'], PASSWORD_ARGON2ID);
        unset($clean['password']);
        return $this->db->transaction(function () use ($actor, $tenant, $clean, $hash): MailboxRecord {
            $domain = $this->domains->liveByName($tenant->id, $clean['domain'])
                ?? throw Failure::field('/address', 'not_a_mail_domain', "{$clean['domain']} is not one of this tenant's mail domains. Add it as a mail domain first.");
            if ($this->mailboxes->liveAddressTaken($clean['address'])) {
                throw Failure::conflict('address_taken', "{$clean['address']} is already a mailbox.");
            }
            if ($this->mailboxes->aliasTaken($clean['address'])) {
                throw Failure::conflict('address_taken', "{$clean['address']} is already an alias of a mailbox.");
            }
            $protocols = $clean['protocols'] ?? Mailbox::DEFAULT_PROTOCOLS;
            $perHour = $clean['send_limit_hour'] ?? SendLimits::DEFAULT_PER_HOUR;
            $perDay = $clean['send_limit_day'] ?? SendLimits::DEFAULT_PER_DAY;
            self::checkLimits($perHour, $perDay);
            $quota = TenantQuota::atCreate($tenant, $clean); // #1550: the tenant's default when none is given
            $forwardTo = $clean['forward_to'] ?? null; // #1754
            if ($forwardTo !== null) {
                ForwardDomainService::refuse($this->db, $tenant->id, $forwardTo);
            }
            $created = $this->mailboxes->create([
                'mail_domain_id' => $domain->id,
                'local_part' => $clean['local_part'],
                'address' => $clean['address'],
                'store_id' => MailDirectory::storeId(),
                'password_hash' => $hash,
                'quota_bytes' => $quota['quota_bytes'],
                'quota_messages' => $quota['quota_messages'],
                'forward_to' => $forwardTo,
                'protocols' => self::protocolSet($protocols),
                'state' => $clean['state'] ?? 'active',
                'send_limit_hour' => $perHour,
                'send_limit_day' => $perDay,
                'password_changed_at' => $this->db->now(),
            ], $actor, $tenant->id);
            if (($clean['aliases'] ?? []) !== []) {
                $this->replaceAliases($tenant, $created->id, $created->address, $clean['aliases']);
                $created = $this->mailboxes->lock($created->id) ?? throw Failure::notFound('mailbox');
            }
            $this->audit->record($actor, $tenant->id, 'mailbox.created', 'mailbox', $created->publicId, [
                'address' => $created->address,
                'aliases' => $created->aliases,
                'quota' => ['bytes' => $created->quotaBytes, 'messages' => $created->quotaMessages],
                'protocols' => $created->protocols,
                'state' => $created->state,
                'send_limits' => ['per_hour' => $created->sendLimitHour, 'per_day' => $created->sendLimitDay],
            ] + ($forwardTo === null ? [] : ['forward_to' => $forwardTo]));
            return $created;
        });
    }

    public function get(Actor $actor, string $tenantPublicId, string $publicId): MailboxRecord
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_READ);
        return $this->mailboxes->find($publicId, $tenant->id) ?? throw Failure::notFound('mailbox');
    }

    /**
     * What the mailbox has sent of its limits (M5.3): this UTC hour and day against send_limits, the new recipients this
     * hour against the pause rule, whether it is paused for sending and why, and the last 24 hours it sent in. A
     * deleted mailbox answers too (what it sent before). virus_outbound (docs/VIRUS-SCANNING.md, V4) counts its
     * messages refused for a virus in the last 30 days, with the newest of them and their traces.
     *
     * @return array<string, mixed>
     */
    public function sendUsage(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_READ);
        $mailbox = $this->mailboxes->find($publicId, $tenant->id) ?? throw Failure::notFound('mailbox');
        $usage = $this->limits->usage($mailbox->id);
        return [
            'object' => 'mailbox_send_usage',
            'mailbox_id' => $mailbox->publicId,
            'send_limits' => ['per_hour' => $mailbox->sendLimitHour, 'per_day' => $mailbox->sendLimitDay],
            'this_hour' => [
                'start' => Time::api($usage['hour_start']),
                'recipients' => $usage['hour_recipients'],
                'new_recipients' => $usage['hour_new_recipients'],
                'new_recipients_limit' => SendLimits::NEW_RECIPIENTS_PER_HOUR,
            ],
            'today' => ['start' => Time::api($usage['day_start']), 'recipients' => $usage['day_recipients']],
            'sending_paused' => $mailbox->sendingPausedAt !== null,
            'sending_paused_at' => Time::api($mailbox->sendingPausedAt),
            'sending_paused_reason' => $mailbox->sendingPausedReason,
            'hours' => array_map(static fn (array $h): array => [
                'start' => Time::api($h['hour_start']),
                'recipients' => $h['recipients'],
                'new_recipients' => $h['new_recipients'],
                'limit_reached' => $h['limit_hit'],
            ], $usage['hours']),
            'virus_outbound' => $this->trace->virusOutbound($tenant->id, $mailbox->address),
        ];
    }

    /** @return Page<MailboxRecord> */
    public function list(Actor $actor, string $tenantPublicId, ListQuery $query): Page
    {
        return $this->mailboxes->list($query, $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_READ)->id);
    }

    /** @param array<string, mixed> $input */
    public function update(Actor $actor, string $tenantPublicId, string $publicId, ?int $version, array $input): MailboxRecord
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_WRITE);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag) so a concurrent change is not overwritten.');
        }
        $found = $this->mailboxes->find($publicId, $tenant->id) ?? throw Failure::notFound('mailbox');
        $offered = $this->offeredProtocols();
        $clean = MailRules::forMailboxUpdate($input, $found->address, $tenant->name, $offered);
        TenantQuota::refuseAboveCap($tenant, $clean['quota_bytes'] ?? null, $clean['quota_messages'] ?? null); // #1550
        $hash = isset($clean['password']) ? password_hash($clean['password'], PASSWORD_ARGON2ID) : null;
        unset($clean['password']);
        return $this->db->transaction(function () use ($actor, $tenant, $found, $version, $clean, $hash, $offered): MailboxRecord {
            $current = $this->mailboxes->lock($found->id) ?? throw Failure::notFound('mailbox');
            if ($current->isDeleted()) {
                throw Failure::conflict('deleted', 'This mailbox is deleted. Restore it before editing it.');
            }
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The mailbox changed since version $version; it is at version {$current->version}. Load it again.");
            }
            $set = [];
            $detail = [];
            if ($hash !== null) {
                $set['password_hash'] = $hash;
                $set['password_changed_at'] = $this->db->now();
                $detail['password'] = 'changed';
                // #687: a new password set by someone else ends every browser session of the mailbox at once
                $ended = $this->db->execute('DELETE FROM mailbox_web_sessions WHERE mailbox_id = ?', [$current->id]);
                if ($ended > 0) {
                    $detail['web_sessions_ended'] = $ended;
                }
            }
            foreach ([
                'quota_bytes' => $current->quotaBytes,
                'quota_messages' => $current->quotaMessages,
                'forward_to' => $current->forwardTo,
                'state' => $current->state,
                'send_limit_hour' => $current->sendLimitHour,
                'send_limit_day' => $current->sendLimitDay,
            ] as $column => $was) {
                if (array_key_exists($column, $clean) && $clean[$column] !== $was) {
                    $set[$column] = $clean[$column];
                    $detail[$column] = ['from' => $was, 'to' => $clean[$column]];
                }
            }
            if (isset($set['forward_to'])) {
                // #1754: only a new address is checked, so an edit of something else passes while its domain is off the list
                ForwardDomainService::refuse($this->db, $tenant->id, $set['forward_to']);
            }
            if (isset($set['send_limit_hour']) || isset($set['send_limit_day'])) {
                self::checkLimits($clean['send_limit_hour'] ?? $current->sendLimitHour, $clean['send_limit_day'] ?? $current->sendLimitDay);
            }
            $paused = $current->sendingPausedAt !== null;
            if (isset($clean['sending_paused']) && $clean['sending_paused'] !== $paused) {
                if ($clean['sending_paused']) {
                    // A person's pause (a mailbox they think is misused) says who, like the automatic one says why.
                    $set['sending_paused_at'] = $this->db->now();
                    $set['sending_paused_reason'] = mb_substr('paused by ' . $actor->labelIn($tenant->id), 0, 255);
                    $this->audit->record($actor, $tenant->id, 'mailbox.sending_paused', 'mailbox', $current->publicId, ['reason' => $set['sending_paused_reason']]);
                } else {
                    $set['sending_paused_at'] = null;
                    $set['sending_paused_reason'] = null;
                    $this->limits->resumed($current->id);
                    $this->audit->record($actor, $tenant->id, 'mailbox.sending_resumed', 'mailbox', $current->publicId, ['was' => $current->sendingPausedReason]);
                }
            }
            if (isset($clean['protocols'])) {
                // a protocol the mail server does not offer now (its extension is absent) is neither shown nor changed
                $protocols = self::protocolSet(array_merge($clean['protocols'], array_diff($current->protocols, $offered)));
                if ($protocols !== implode(',', $current->protocols)) {
                    $set['protocols'] = $protocols;
                    $detail['protocols'] = ['from' => $current->protocols, 'to' => $protocols === '' ? [] : explode(',', $protocols)];
                }
            }
            if (isset($clean['aliases'])) {
                $changed = $this->replaceAliases($tenant, $current->id, $current->address, $clean['aliases']);
                if ($changed['added'] !== [] || $changed['removed'] !== []) {
                    $detail['aliases'] = $changed;
                }
            }
            // M8.3: the litigation hold, with its own audit event (mailbox.hold_placed, .hold_updated, .hold_removed)
            if (isset($clean['litigation_hold'])) {
                // #969: lifted only from a level above whoever placed it, with the address typed in
                $hold = LitigationHold::change($clean['litigation_hold'], $current->holdAt, $current->holdReason, $current->holdByLevel, 'hold', $this->db->now(), $actor->labelIn($tenant->id), LitigationHold::level($actor, $tenant->id), $tenant->isChild(), $current->address);
                if ($hold !== null) {
                    $set += $hold['set'];
                    $this->audit->record($actor, $tenant->id, 'mailbox.' . $hold['action'], 'mailbox', $current->publicId, ['address' => $current->address] + $hold['detail']);
                }
            }
            if ($set !== [] || isset($detail['aliases'])) {
                // aliases live in their own table; the mailbox's version still moves, so an edit made from the old list fails
                $this->mailboxes->update($current->id, $version, $set) || throw Failure::preconditionFailed('The mailbox changed while you saved. Load it again.');
                if ($detail !== []) {
                    $this->audit->record($actor, $tenant->id, 'mailbox.updated', 'mailbox', $current->publicId, $detail);
                }
            }
            return $this->mailboxes->lock($current->id) ?? throw Failure::notFound('mailbox');
        });
    }

    public function delete(Actor $actor, string $tenantPublicId, string $publicId): MailboxRecord
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): MailboxRecord {
            $mailbox = $this->mailboxes->find($publicId, $tenant->id) ?? throw Failure::notFound('mailbox');
            if ($mailbox->isDeleted()) {
                return $mailbox;
            }
            $this->mailboxes->softDelete($mailbox->id, $actor);
            $this->audit->record($actor, $tenant->id, 'mailbox.deleted', 'mailbox', $mailbox->publicId, ['address' => $mailbox->address]);
            // M8.5: an import into it ends, and its sign-in and refresh token go at once; restoring does not bring it back
            foreach ((new MailboxImportRepository($this->db))->cancelLive($mailbox->id, 'mailbox_deleted') as $import) {
                $this->audit->record($actor, $tenant->id, 'mailbox.import_cancelled', 'mailbox', $mailbox->publicId, ['import' => $import, 'reason' => 'mailbox_deleted']);
            }
            // #1031: its linked accounts pause and their passwords go at once; after a restore each takes a new password
            foreach ((new LinkedAccountRepository($this->db))->pauseForDeletedMailbox($mailbox->id) as $linked) {
                $this->audit->record($actor, $tenant->id, 'mailbox.linked_account_paused', 'mailbox', $mailbox->publicId, ['linked_account' => $linked, 'reason' => 'mailbox_deleted']);
            }
            return $this->mailboxes->find($publicId, $tenant->id) ?? throw Failure::notFound('mailbox');
        });
    }

    public function restore(Actor $actor, string $tenantPublicId, string $publicId): MailboxRecord
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): MailboxRecord {
            $found = $this->mailboxes->find($publicId, $tenant->id) ?? throw Failure::notFound('mailbox');
            $mailbox = $this->mailboxes->lock($found->id) ?? throw Failure::notFound('mailbox');
            if (!$mailbox->isDeleted()) {
                throw Failure::conflict('not_deleted', 'This mailbox is not deleted.');
            }
            if ($tenant->isInactive()) {
                throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore the tenant first.');
            }
            if ($mailbox->mailDomainDeletedAt !== null) {
                throw Failure::conflict('parent_deleted', 'The mail domain of this mailbox is deleted. Restore it first.');
            }
            if ($this->mailboxes->liveAddressTaken($mailbox->address, $mailbox->id)) {
                throw Failure::conflict('restore_conflict', "{$mailbox->address} is a mailbox again since this one was deleted. Delete that one first.");
            }
            if ($this->mailboxes->aliasTaken($mailbox->address)) {
                throw Failure::conflict('restore_conflict', "{$mailbox->address} is an alias of another mailbox since this one was deleted. Remove that alias first.");
            }
            $this->mailboxes->restore($mailbox->id);
            $this->audit->record($actor, $tenant->id, 'mailbox.restored', 'mailbox', $mailbox->publicId, ['address' => $mailbox->address]);
            return $this->mailboxes->find($publicId, $tenant->id) ?? throw Failure::notFound('mailbox');
        });
    }

    /** @return array<string, mixed> */
    public function previewHardDelete(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_DELETE);
        $mailbox = $this->mailboxes->find($publicId, $tenant->id) ?? throw Failure::notFound('mailbox');
        NotDeleted::refuse($mailbox->isDeleted(), 'mailbox');
        $plan = $this->plan($mailbox);
        return $plan->toApi() + ($plan->isBlocked() ? ['confirm_token' => null, 'expires_at' => null] : $this->tokens->issue($actor, $plan));
    }

    /** Whether the tenant has a litigation hold on every mailbox (M8.3). */
    private function tenantOnHold(int $tenantId): bool
    {
        return $this->db->value('SELECT mail_hold_at FROM tenants WHERE id = ?', [$tenantId]) !== null;
    }

    public function hardDelete(Actor $actor, string $tenantPublicId, string $publicId, ?string $token): void
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MAILBOXES_DELETE);
        $this->db->transaction(function () use ($actor, $tenant, $publicId, $token): void {
            $found = $this->mailboxes->find($publicId, $tenant->id) ?? throw Failure::notFound('mailbox');
            $mailbox = $this->mailboxes->lock($found->id) ?? throw Failure::notFound('mailbox');
            NotDeleted::refuse($mailbox->isDeleted(), 'mailbox');
            $plan = $this->plan($mailbox);
            if ($plan->isBlocked()) {
                throw Failure::conflict('blocked', 'Something still depends on this mailbox.', ['blocked_by' => $plan->blockers()]);
            }
            $this->tokens->consume($token, $actor, $plan);
            $this->references->detach(Actor::MAILBOX, $mailbox->id);
            // the store ids before the row goes, in this transaction: mail_store.erase erases the mail (#1571)
            $this->erasures?->forMailbox($tenant->id, $mailbox->id);
            $this->mailboxes->hardDelete($mailbox->id);
            $this->audit->record($actor, $tenant->id, 'mailbox.erased', 'mailbox', $mailbox->publicId, ['address' => $mailbox->address] + $plan->toApi());
        });
    }

    /** What erasing the mailbox does: the row and its password hash go, and the mail server erases its stored mail. */
    public function plan(MailboxRecord $mailbox): DeletionPlan
    {
        $plan = (new DeletionPlan('mailbox', $mailbox->publicId, $mailbox->address))
            // M8.3: mail under a litigation hold is never erased; the hold is lifted first, by a person, on purpose
            ->blockIf($mailbox->holdAt !== null, 'litigation_hold', 1, 'A litigation hold on this mailbox; lift it first')
            ->blockIf($this->tenantOnHold($mailbox->tenantId), 'litigation_hold', 1, "A litigation hold on every mailbox of this mailbox's tenant")
            ->cascade('mail_store', 1, "The mailbox's messages, held mail, settings, calendars and contacts are erased from the mail server within minutes; backups keep them until they rotate (14 days)");
        // Its aliases and app passwords (M5.2) go with it.
        $aliases = count($mailbox->aliases);
        if ($aliases > 0) {
            $plan->cascade('mail_alias', $aliases, 'The aliases of this mailbox; their addresses become free');
        }
        $appPasswords = (int) $this->db->value('SELECT COUNT(*) FROM mailbox_app_passwords WHERE mailbox_id = ?', [$mailbox->id]);
        if ($appPasswords > 0) {
            $plan->cascade('mailbox_app_password', $appPasswords, 'The app passwords of this mailbox');
        }
        // Its imports (M8.5), ended when it was deleted, go with it; the mail they brought in is the store's.
        $imports = (new MailboxImportRepository($this->db))->countFor($mailbox->id);
        if ($imports > 0) {
            $plan->cascade('mailbox_import', $imports, 'The records of the imports of mail into this mailbox; the imported mail is in the store');
        }
        // Its linked accounts (#1031) go with it; nothing changes at the other providers.
        $linked = (new LinkedAccountRepository($this->db))->countFor($mailbox->id);
        if ($linked > 0) {
            $plan->cascade('linked_account', $linked, 'The accounts at other providers linked to this mailbox; nothing changes at those providers');
        }
        // Its settings document (#2235) goes with it.
        if ($this->db->value('SELECT 1 FROM mailbox_settings WHERE mailbox_id = ?', [$mailbox->id]) !== null) {
            $plan->cascade('mailbox_settings', 1, 'The settings of the webmail and the apps saved for this mailbox');
        }
        // Its memberships of shared mailboxes (M8.2b) go with it; the shared mailboxes stay.
        $memberships = (int) $this->db->value('SELECT COUNT(*) FROM mailbox_members WHERE member_id = ?', [$mailbox->id]);
        if ($memberships > 0) {
            $plan->cascade('mailbox_member', $memberships, 'Its memberships of shared mailboxes; the shared mailboxes stay');
        }
        $this->domains->addCatchAllTo($plan, $mailbox->id); // #1704
        // What it sent to other domains (M2.3) names it: those records keep its address as a label.
        $this->references->addTo($plan, Actor::MAILBOX, $mailbox->id);
        return $plan;
    }

    /**
     * Make the mailbox's aliases exactly $aliases (already valid addresses, MailRules): each in one of the tenant's live
     * mail domains, not the mailbox's own address, no live mailbox's address and no other mailbox's alias.
     *
     * @param list<string> $aliases
     * @return array{added: list<string>, removed: list<string>}
     */
    private function replaceAliases(Tenant $tenant, int $mailboxId, string $own, array $aliases): array
    {
        $domains = [];
        foreach ($aliases as $i => $alias) {
            $domain = substr($alias, (int) strrpos($alias, '@') + 1);
            if ($alias === $own) {
                throw Failure::field("/aliases/$i", 'own_address', "$alias is the mailbox's own address.");
            }
            $domains[$alias] = ($this->domains->liveByName($tenant->id, $domain)
                ?? throw Failure::field("/aliases/$i", 'not_a_mail_domain', "$domain is not one of this tenant's mail domains."))->id;
            if ($this->mailboxes->liveAddressTaken($alias)) {
                throw Failure::conflict('address_taken', "$alias is already a mailbox.");
            }
            if ($this->mailboxes->aliasTaken($alias, $mailboxId)) {
                throw Failure::conflict('address_taken', "$alias is already an alias of another mailbox.");
            }
        }
        return $this->mailboxes->replaceAliases($tenant->id, $mailboxId, $domains);
    }

    private static function checkLimits(int $perHour, int $perDay): void
    {
        if ($perHour > $perDay) {
            throw Failure::field('/send_limits/per_hour', 'out_of_range', 'The hourly send limit cannot be higher than the daily one (' . number_format($perDay) . ').');
        }
    }

    /**
     * The column's value: the core's protocols in their order, then the extensions', each once and of package ext's
     * form, at most Mailbox::MAX_PROTOCOLS (migration 0051).
     *
     * @param list<string> $protocols
     */
    private static function protocolSet(array $protocols): string
    {
        $core = array_values(array_intersect(Mailbox::PROTOCOLS, $protocols));
        $others = array_values(array_filter(array_diff(array_unique($protocols), Mailbox::PROTOCOLS), Extensions\MailServerExtensions::validName(...)));
        return implode(',', array_slice(array_merge($core, $others), 0, Mailbox::MAX_PROTOCOLS));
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
