<?php

declare(strict_types=1);

namespace Mailkern\Tenants;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\ListQuery;
use Mailkern\Db\Page;
use Mailkern\Db\Connection;
use Mailkern\Deletion\ConfirmTokens;
use Mailkern\Deletion\DeletionPlan;
use Mailkern\Deletion\NotDeleted;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Time;
use Mailkern\MailServer\DomainIcons\DomainIconService;
use Mailkern\Retention\LitigationHold;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;

/**
 * Tenants. Platform operators manage every tenant (tenants.*); a parent tenant manages its children
 * (child_tenants.*, slice 12): its API keys with the tenants scopes, and its members with their role, create,
 * read, edit (name, status, limits), delete, restore and erase them. One level: a child has no children.
 *
 * Delete rules (docs/PLAN.md section 5): soft delete leaves every child row as it is and makes the tenant's
 * API keys stop authenticating, and a parent's soft delete does the same for its children (they are deleted
 * by inheritance and come back with it); a suspended parent's children do not send. Hard delete cascades the
 * tenant's rows, is blocked while one of its jobs runs, a message is being handed to SES, or it has a child
 * (soft-deleted ones included), and leaves one platform audit event that records the erasure.
 */
final class TenantService
{
    public function __construct(
        private readonly Connection $db,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
        private readonly ConfirmTokens $tokens,
        // the tenant's domain icons, removed from mk-mail's store before the tenant is erased (#1495)
        private readonly ?DomainIconService $icons = null,
        // the erasure of the tenant's mail from mk-mail's store (#1546, #1571), written with the tenant's erasure
        private readonly ?\Mailkern\MailServer\MailStoreErasures $erasures = null,
    ) {
    }

    /** @param array<string, mixed> $input */
    public function create(Actor $actor, array $input): Tenant
    {
        Access::requireOperator($actor);
        $clean = TenantRules::forCreate($input);
        return $this->db->transaction(function () use ($actor, $clean): Tenant {
            $tenant = $this->tenants->create(['name' => $clean['name'], 'status' => $clean['status'] ?? 'active', 'limits' => $clean['limits'] ?? null, 'retention' => $clean['retention'] ?? null, 'soft_bounces' => $clean['soft_bounces'] ?? null], $actor);
            $this->audit->record($actor, $tenant->id, 'tenant.created', 'tenant', $tenant->publicId, ['name' => $tenant->name]);
            $this->recordCreatedOnPlatform($actor, $tenant, null);
            return $tenant;
        });
    }

    public function get(Actor $actor, string $publicId): Tenant
    {
        Access::requireOperator($actor);
        return $this->tenants->find($publicId) ?? throw Failure::notFound('tenant');
    }

    /** @return Page<Tenant> */
    public function list(Actor $actor, ListQuery $query): Page
    {
        Access::requireOperator($actor);
        return $this->tenants->list($query);
    }

    /** @param array<string, mixed> $input */
    public function update(Actor $actor, string $publicId, ?int $version, array $input): Tenant
    {
        Access::requireOperator($actor);
        return $this->edit($actor, $this->get($actor, $publicId), $version, $input, null);
    }

    public function delete(Actor $actor, string $publicId): Tenant
    {
        Access::requireOperator($actor);
        return $this->remove($actor, $this->get($actor, $publicId), null);
    }

    public function restore(Actor $actor, string $publicId): Tenant
    {
        Access::requireOperator($actor);
        return $this->bringBack($actor, $this->get($actor, $publicId), null);
    }

    /** @return array<string, mixed> the preview with its confirmation token */
    public function previewHardDelete(Actor $actor, string $publicId): array
    {
        return $this->preview($actor, $this->get($actor, $publicId));
    }

    public function hardDelete(Actor $actor, string $publicId, ?string $token): void
    {
        Access::requireOperator($actor);
        $this->erase($actor, $this->get($actor, $publicId), $token, null);
    }

    // Child tenants (slice 12): /v1/tenants/{tenant}/children, reached through the parent.

    /** @return Page<Tenant> a parent's children; a tenant that is itself a child has none */
    public function listChildren(Actor $actor, string $parentPublicId, ListQuery $query): Page
    {
        $parent = $this->parentFor($actor, $parentPublicId, Scope::TENANTS_READ);
        if ($parent->isChild()) {
            return new Page([], null);
        }
        return $this->tenants->list($query, null, ['parent_tenant_id' => $parent->id]);
    }

    /** @param array<string, mixed> $input name, status, limits */
    public function createChild(Actor $actor, string $parentPublicId, array $input): Tenant
    {
        $parent = $this->parentFor($actor, $parentPublicId, Scope::TENANTS_WRITE);
        if ($parent->isChild()) {
            // One level (docs/PLAN.md section 12). Worded so a child learns nothing about the tenant above it.
            throw Failure::forbidden('cannot_have_children', 'This tenant cannot create tenants.');
        }
        if ($parent->isInactive()) {
            throw Failure::conflict('deleted', 'This tenant is deleted. Restore it before creating tenants in it.');
        }
        $clean = TenantRules::forCreate($input);
        if (isset($clean['limits'])) {
            $clean['limits'] = self::keepStorageCap($input, self::keepQuarantineCap($actor, $input, $clean['limits'], null), null);
        }
        return $this->db->transaction(function () use ($actor, $parent, $clean): Tenant {
            $child = $this->tenants->create(['parent_tenant_id' => $parent->id, 'name' => $clean['name'], 'status' => $clean['status'] ?? 'active', 'limits' => $clean['limits'] ?? null, 'retention' => $clean['retention'] ?? null, 'soft_bounces' => $clean['soft_bounces'] ?? null], $actor);
            $this->audit->record($actor, $child->id, 'tenant.created', 'tenant', $child->publicId, ['name' => $child->name]);
            $this->audit->record($actor, $parent->id, 'child_tenant.created', 'tenant', $child->publicId, ['name' => $child->name]);
            $this->recordCreatedOnPlatform($actor, $child, $parent);
            return $child;
        });
    }

    public function getChild(Actor $actor, string $parentPublicId, string $childPublicId): Tenant
    {
        return $this->childOf($this->parentFor($actor, $parentPublicId, Scope::TENANTS_READ), $childPublicId);
    }

    /** @param array<string, mixed> $input */
    public function updateChild(Actor $actor, string $parentPublicId, string $childPublicId, ?int $version, array $input): Tenant
    {
        $parent = $this->parentFor($actor, $parentPublicId, Scope::TENANTS_WRITE);
        return $this->edit($actor, $this->childOf($parent, $childPublicId), $version, $input, $parent);
    }

    public function deleteChild(Actor $actor, string $parentPublicId, string $childPublicId): Tenant
    {
        $parent = $this->parentFor($actor, $parentPublicId, Scope::TENANTS_DELETE);
        return $this->remove($actor, $this->childOf($parent, $childPublicId), $parent);
    }

    public function restoreChild(Actor $actor, string $parentPublicId, string $childPublicId): Tenant
    {
        $parent = $this->parentFor($actor, $parentPublicId, Scope::TENANTS_DELETE);
        return $this->bringBack($actor, $this->childOf($parent, $childPublicId), $parent);
    }

    /** @return array<string, mixed> */
    public function previewChildHardDelete(Actor $actor, string $parentPublicId, string $childPublicId): array
    {
        $parent = $this->parentFor($actor, $parentPublicId, Scope::TENANTS_DELETE);
        return $this->preview($actor, $this->childOf($parent, $childPublicId));
    }

    public function hardDeleteChild(Actor $actor, string $parentPublicId, string $childPublicId, ?string $token): void
    {
        $parent = $this->parentFor($actor, $parentPublicId, Scope::TENANTS_DELETE);
        $this->erase($actor, $this->childOf($parent, $childPublicId), $token, $parent);
    }

    public function plan(Tenant $tenant): DeletionPlan
    {
        $plan = new DeletionPlan('tenant', $tenant->publicId, $tenant->name);
        $counts = $this->tenants->childCounts($tenant->id);
        return $plan
            ->blockIf($counts['child_tenants'] > 0, 'tenant', $counts['child_tenants'], 'Child tenants of this tenant, deleted ones included; erase them first')
            ->cascade('api_key', $counts['api_keys'], 'API keys of this tenant, deleted ones included')
            ->cascade('membership', $counts['memberships'], 'Memberships of this tenant, removed ones included (the people stay)')
            ->cascade('profile_picture', $counts['user_pictures'], 'Profile pictures of the people this leaves without any tenant (the people stay, with their initials)')
            ->cascade('ses_connection', $counts['ses_connections'], 'SES connections of this tenant with their stored AWS keys, deleted ones included')
            ->cascade('ses_quota_sample', $counts['ses_quota_samples'], 'Quota readings of those connections')
            ->cascade('sending_domain', $counts['sending_domains'], "Sending domains of this tenant, deleted ones included (their SES identities stay in the tenant's AWS account)")
            ->cascade('dns_record', $counts['dns_records'], 'DNS records Mailkern generated for those domains (the records published at the DNS host stay)')
            ->cascade('mail_domain', $counts['mail_domains'], 'Domains this tenant receives mail for, deleted ones included')
            ->cascade('mailbox', $counts['mailboxes'], "Mailboxes of this tenant with their password hashes, deleted ones included; the mail server erases all the tenant's stored mail, calendars and contacts within minutes, and backups keep them until they rotate (14 days)")
            ->cascade('suppression', $counts['suppressions'], 'Suppressed addresses of this tenant, released ones included: the addresses are erased')
            ->cascade('message', $counts['messages'], 'Messages of this tenant, deleted ones included, with their recipients')
            ->cascade('message_body', $counts['message_bodies'], 'The bodies of those messages (their MIME)')
            ->cascade('delivery_attempt', $counts['delivery_attempts'], 'Each call to SES for those messages')
            ->cascade('delivery_event', $counts['delivery_events'], 'The timelines of those messages')
            ->cascade('raw_event', $counts['raw_events'], "SES feedback received for this tenant's connections, as SNS sent it")
            ->cascade('webhook_endpoint', $counts['webhook_endpoints'], 'Webhook endpoints of this tenant with their signing secrets, deleted ones included')
            ->cascade('webhook_delivery', $counts['webhook_deliveries'], 'Every delivery to those endpoints, with the bodies sent')
            ->cascade('outbox_event', $counts['outbox_events'], 'Events of this tenant for its webhook endpoints (each is kept a week after it was handed over)')
            ->cascade('notice', $counts['notices'], 'Notices Mailkern showed to the owners of this tenant')
            ->cascade('usage_day', $counts['usage_days'], 'Usage counted per day for this tenant')
            ->cascade('mail_trace_event', $counts['mail_trace_events'], 'Every step of the mail of this tenant through the mail server (the mail trace)')
            ->blockIf($counts['sending_messages'] > 0, 'message', $counts['sending_messages'], 'Messages being handed to SES right now; wait until they are accepted or fail')
            ->cascade('audit_event', $counts['audit_events'], "The tenant's audit trail (the platform keeps one record of its creation and one of this erasure: id, name, who and when)")
            ->cascade('job', $counts['queued_jobs'], 'Jobs of this tenant that are not running')
            ->blockIf($counts['running_jobs'] > 0, 'job', $counts['running_jobs'], 'Jobs of this tenant that are running now; wait until they finish')
            // M8.3: mail under a litigation hold is never erased; the hold is lifted first, by a person, on purpose
            ->blockIf($tenant->onHold(), 'litigation_hold', 1, 'A litigation hold on every mailbox of this tenant; lift it first')
            ->blockIf($counts['held_mailboxes'] > 0, 'litigation_hold', $counts['held_mailboxes'], 'Mailboxes of this tenant on litigation hold; lift their holds first');
    }

    /**
     * The tenant whose children a request is about: an operator reaches every tenant; a parent's key and its
     * members reach their own tenant, with the scope. A tenant the actor does not reach does not exist (404).
     */
    private function parentFor(Actor $actor, string $parentPublicId, string $scope): Tenant
    {
        $parent = $this->tenants->find($parentPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $parent->id, 'tenant');
        Access::requireScope($actor, $scope, $parent->id);
        return $parent;
    }

    /** A child of the parent; any other tenant (a sibling's child, the parent itself, a stranger) is 404. */
    private function childOf(Tenant $parent, string $childPublicId): Tenant
    {
        $child = $this->tenants->find($childPublicId);
        if ($child === null || $child->parentTenantId !== $parent->id) {
            throw Failure::notFound('tenant');
        }
        return $child;
    }

    /** @param array<string, mixed> $input */
    private function edit(Actor $actor, Tenant $tenant, ?int $version, array $input, ?Tenant $parent): Tenant
    {
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag) so a concurrent change is not overwritten.');
        }
        $clean = TenantRules::forUpdate($input);
        return $this->db->transaction(function () use ($actor, $tenant, $version, $clean, $parent, $input): Tenant {
            $current = $this->tenants->lock($tenant->id) ?? throw Failure::notFound('tenant');
            if ($current->isDeleted()) {
                throw Failure::conflict('deleted', 'This tenant is deleted. Restore it before editing it.');
            }
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The tenant changed since version $version; it is at version {$current->version}. Load it again.");
            }
            if (isset($clean['limits'])) {
                $clean['limits'] = self::keepStorageCap($input, self::keepQuarantineCap($actor, $input, $clean['limits'], $current->quarantineCapBytes()), $current);
            }
            // M8.3: the litigation hold on every mailbox of the tenant, with its own audit event
            // #969: lifted only from a level above whoever placed it, with the tenant's name typed in
            $hold = isset($clean['litigation_hold']) ? LitigationHold::change($clean['litigation_hold'], $current->mailHoldAt, $current->mailHoldReason, $current->mailHoldByLevel, 'mail_hold', $this->db->now(), $actor->labelIn($current->id), LitigationHold::level($actor, $current->id), $current->isChild(), $current->name) : null;
            $fields = array_keys($clean);
            unset($clean['litigation_hold']);
            if (!$this->tenants->update($current->id, $version, $clean + ($hold['set'] ?? []))) {
                throw Failure::preconditionFailed('The tenant changed while you saved. Load it again.');
            }
            if ($hold !== null) {
                $this->audit->record($actor, $current->id, 'tenant.mail_' . $hold['action'], 'tenant', $current->publicId, $hold['detail']);
            }
            $detail = ['fields' => $fields];
            if (isset($clean['limits'])) {
                // A limit decides whether a tenant's mail goes out today: who set what is worth keeping.
                $detail['limits'] = json_decode($clean['limits'], true);
            }
            if (isset($clean['retention'])) {
                // How long mail is kept decides what is erased: who set what is worth keeping (slice 13).
                $detail['retention'] = json_decode($clean['retention'], true);
            }
            if (isset($clean['soft_bounces'])) {
                // The rule decides which addresses get suppressed (#291).
                $detail['soft_bounces'] = json_decode($clean['soft_bounces'], true);
            }
            if (isset($clean['status'])) {
                $detail['status'] = $clean['status'];
            }
            $this->record($actor, $current, 'updated', $detail, $parent);
            return $this->tenants->byId($current->id) ?? throw Failure::notFound('tenant');
        });
    }

    /**
     * The quarantine's cap (#1549) protects the platform's disk: only operators set it. Anyone else (a parent on its
     * child) keeps the value that is there; sending a different one is refused. Leaving it out keeps it, for everyone,
     * so the child form's other limits can be saved without it.
     *
     * @param array<string, mixed> $input
     * @return string the limits JSON to store
     */
    private static function keepQuarantineCap(Actor $actor, array $input, string $limits, ?int $current): string
    {
        /** @var array<string, mixed> $clean */
        $clean = json_decode($limits, true, 4, JSON_THROW_ON_ERROR);
        $given = is_array($input['limits'] ?? null) && array_key_exists('quarantine_bytes', $input['limits']);
        if ($given && $actor->operator) {
            return $limits;
        }
        if ($given && $clean['quarantine_bytes'] !== $current) {
            throw Failure::forbidden('operator_required', 'Only platform operators can set the quarantine cap.');
        }
        $clean['quarantine_bytes'] = $current; // left out (any form but the operators' tenant form): kept
        return json_encode($clean, JSON_THROW_ON_ERROR);
    }

    /**
     * The mail storage cap (#1550) is set like the daily limit: by operators on any tenant and by a parent on its
     * children (a child's own people cannot reach tenants.update). Leaving a key out keeps it, as the quarantine cap's
     * does, so an older client that sends daily_messages only never wipes a cap.
     *
     * @param array<string, mixed> $input
     * @return string the limits JSON to store
     */
    private static function keepStorageCap(array $input, string $limits, ?Tenant $current): string
    {
        /** @var array<string, mixed> $clean */
        $clean = json_decode($limits, true, 4, JSON_THROW_ON_ERROR);
        $given = is_array($input['limits'] ?? null) ? $input['limits'] : [];
        foreach (['mail_storage_bytes' => $current?->storageCapBytes(), 'mail_storage_messages' => $current?->storageCapMessages()] as $key => $was) {
            if (!array_key_exists($key, $given)) {
                $clean[$key] = $was;
            }
        }
        return json_encode($clean, JSON_THROW_ON_ERROR);
    }

    /**
     * The tenant as its owners see it for the default mailbox quota and the storage cap (#1550, the Mail defaults
     * card and the mailbox create form): mailboxes:read, as tenants.get is for operators only.
     */
    public function mailDefaults(Actor $actor, string $tenantPublicId): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, Scope::MAILBOXES_READ, $tenant->id);
        return $tenant;
    }

    /**
     * The tenant's default mailbox quota (#1550, decision Q3), set by its owners (mailboxes:write): copied into each
     * mailbox and shared mailbox created without a quota of its own, and never into one that exists. A default above
     * the tenant's cap is refused, as it could never be reached.
     *
     * @param array<string, mixed> $input {"quota": {"bytes": ?int, "messages": ?int}}; a key left out is kept
     */
    public function setMailDefaults(Actor $actor, string $tenantPublicId, array $input): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, Scope::MAILBOXES_WRITE, $tenant->id);
        $clean = TenantRules::forMailDefaults($input);
        return $this->db->transaction(function () use ($actor, $tenant, $clean): Tenant {
            $current = $this->tenants->lock($tenant->id) ?? throw Failure::notFound('tenant');
            if ($current->isDeleted()) {
                throw Failure::conflict('deleted', 'This tenant is deleted. Restore it before editing it.');
            }
            $set = [];
            $detail = [];
            foreach (['mail_default_quota_bytes' => $current->mailDefaultQuotaBytes, 'mail_default_quota_messages' => $current->mailDefaultQuotaMessages] as $column => $was) {
                if (array_key_exists($column, $clean) && $clean[$column] !== $was) {
                    $set[$column] = $clean[$column];
                    $detail[substr($column, strlen('mail_default_quota_'))] = ['from' => $was, 'to' => $clean[$column]];
                }
            }
            $bytes = array_key_exists('mail_default_quota_bytes', $clean) ? $clean['mail_default_quota_bytes'] : $current->mailDefaultQuotaBytes;
            $messages = array_key_exists('mail_default_quota_messages', $clean) ? $clean['mail_default_quota_messages'] : $current->mailDefaultQuotaMessages;
            if ($bytes !== null && $current->storageCapBytes() !== null && $bytes > $current->storageCapBytes()) {
                throw Failure::field('/quota/bytes', 'above_tenant_cap', "The default quota cannot be above the tenant's mail storage cap (" . number_format($current->storageCapBytes()) . ' bytes).');
            }
            if ($messages !== null && $current->storageCapMessages() !== null && $messages > $current->storageCapMessages()) {
                throw Failure::field('/quota/messages', 'above_tenant_cap', "The default quota cannot be above the tenant's cap on stored messages (" . number_format($current->storageCapMessages()) . ').');
            }
            if ($set === []) {
                return $current;
            }
            if (!$this->tenants->update($current->id, $current->version, $set)) {
                throw Failure::preconditionFailed('The tenant changed while you saved. Load it again.');
            }
            $this->audit->record($actor, $current->id, 'tenant.mail_defaults_changed', 'tenant', $current->publicId, ['quota' => $detail]);
            return $this->tenants->byId($current->id) ?? throw Failure::notFound('tenant');
        });
    }

    private function remove(Actor $actor, Tenant $tenant, ?Tenant $parent): Tenant
    {
        return $this->db->transaction(function () use ($actor, $tenant, $parent): Tenant {
            if ($tenant->isDeleted()) {
                return $tenant;
            }
            $this->tenants->softDelete($tenant->id, $actor);
            $this->record($actor, $tenant, 'deleted', [], $parent);
            return $this->tenants->byId($tenant->id) ?? throw Failure::notFound('tenant');
        });
    }

    private function bringBack(Actor $actor, Tenant $tenant, ?Tenant $parent): Tenant
    {
        return $this->db->transaction(function () use ($actor, $tenant, $parent): Tenant {
            if (!$tenant->isDeleted()) {
                throw Failure::conflict('not_deleted', 'This tenant is not deleted.');
            }
            if ($tenant->parentDeletedAt !== null) {
                throw Failure::conflict('parent_deleted', 'The tenant this one belongs to is deleted. Restore that one first.');
            }
            $this->tenants->restore($tenant->id);
            $this->record($actor, $tenant, 'restored', [], $parent);
            return $this->tenants->byId($tenant->id) ?? throw Failure::notFound('tenant');
        });
    }

    /** @return array<string, mixed> */
    private function preview(Actor $actor, Tenant $tenant): array
    {
        NotDeleted::refuse($tenant->isDeleted(), 'tenant');
        $plan = $this->plan($tenant);
        return $plan->toApi() + ($plan->isBlocked() ? ['confirm_token' => null, 'expires_at' => null] : $this->tokens->issue($actor, $plan));
    }

    private function erase(Actor $actor, Tenant $tenant, ?string $token, ?Tenant $parent): void
    {
        $this->db->transaction(function () use ($actor, $tenant, $token, $parent): void {
            $locked = $this->tenants->lock($tenant->id) ?? throw Failure::notFound('tenant');
            NotDeleted::refuse($locked->isDeleted(), 'tenant');
            $plan = $this->plan($locked);
            if ($plan->isBlocked()) {
                throw Failure::conflict('blocked', 'Something still depends on this tenant.', ['blocked_by' => $plan->blockers()]);
            }
            $this->tokens->consume($token, $actor, $plan);
            // its domain icons first (#1495): mk-mail not answering stops the erasure, and nothing is erased
            $this->icons?->removeBeforeErasure($locked->id);
            // its mail store's id before the row goes, in this transaction: mail_store.erase erases its mail (#1571)
            $this->erasures?->forTenant($locked->id);
            $this->tenants->eraseWithChildren($locked->id);
            // The platform's record of the erasure, kept for good like platform.tenant_created (work item #709): the
            // tenant's own trail goes with it, so this one says when the tenant was made as well.
            $this->audit->record($actor, null, 'tenant.erased', 'tenant', $locked->publicId, ['name' => $locked->name, 'created_at' => Time::api($locked->createdAt)] + $plan->toApi());
            if ($parent !== null) {
                $this->audit->record($actor, $parent->id, 'child_tenant.erased', 'tenant', $locked->publicId, ['name' => $locked->name]);
            }
        });
    }

    /**
     * The platform's own record that a tenant was made (work item #709): outside the tenant's trail (tenant_id NULL),
     * so erasing the tenant leaves it, and kept for good (the retention purge's lifecycle records). It holds the tenant's id
     * and name at the time and its parent's id; who and when are the event's own. Nothing else about the tenant.
     */
    private function recordCreatedOnPlatform(Actor $actor, Tenant $tenant, ?Tenant $parent): void
    {
        $this->audit->record($actor, null, 'platform.tenant_created', 'tenant', $tenant->publicId, ['name' => $tenant->name, 'parent_tenant_id' => $parent?->publicId]);
    }

    /**
     * The audit trail of a change to a tenant: in the tenant's own trail, and, when its parent made it, in the
     * parent's trail too (child_tenant.*), so the parent keeps the history of its children.
     *
     * @param array<string, mixed> $detail
     */
    private function record(Actor $actor, Tenant $tenant, string $what, array $detail, ?Tenant $parent): void
    {
        $this->audit->record($actor, $tenant->id, "tenant.$what", 'tenant', $tenant->publicId, $detail);
        if ($parent !== null) {
            $this->audit->record($actor, $parent->id, "child_tenant.$what", 'tenant', $tenant->publicId, $detail);
        }
    }
}
