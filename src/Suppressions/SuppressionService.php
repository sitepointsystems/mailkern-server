<?php

declare(strict_types=1);

namespace Mailkern\Suppressions;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Db\ListQuery;
use Mailkern\Db\Page;
use Mailkern\Deletion\ConfirmTokens;
use Mailkern\Deletion\DeletionPlan;
use Mailkern\Deletion\NotDeleted;
use Mailkern\Kernel\Failure;
use Mailkern\Shared\Crypto\LookupHasher;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * A tenant's suppressions: create, read, list, update (reason and note), soft delete, restore and hard delete
 * (docs/PLAN.md section 4), plus CSV import and export.
 *
 * - Soft delete releases the address: mail may reach it again. The row stays, so restore suppresses it again,
 *   unless the address was suppressed anew meanwhile (restore_conflict).
 * - Hard delete erases the row and with it the address, for good. Audit events never held the address, only
 *   the suppression's id, reason and source, so nothing of it is left.
 * - Erasing the tenant erases its suppressions.
 *
 * Feedback (slice 8) adds suppressions through SuppressionList, not through here.
 */
final class SuppressionService
{
    public const int EXPORT_MAX = 100_000;

    public function __construct(
        private readonly Connection $db,
        private readonly SuppressionRepository $suppressions,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
        private readonly ConfirmTokens $tokens,
        private readonly LookupHasher $hasher,
    ) {
    }

    /** @param array<string, mixed> $input */
    public function create(Actor $actor, string $tenantPublicId, array $input): Suppression
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SUPPRESSIONS_WRITE);
        $clean = SuppressionRules::forCreate($input);
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore it before suppressing addresses.');
        }
        $hash = $this->hasher->email($clean['email']);
        return $this->db->transaction(function () use ($actor, $tenant, $clean, $hash): Suppression {
            $live = $this->suppressions->liveByHash($tenant->id, $hash);
            $created = $live === null ? $this->suppressions->addUnlessLive($tenant->id, $clean['email'], $hash, $clean['reason'], 'manual', $clean['note'], $actor) : null;
            if ($created === null) {
                $live ??= $this->suppressions->liveByHash($tenant->id, $hash);
                throw Failure::field('/email', 'taken', 'This address is already suppressed' . ($live !== null ? " ({$live->publicId}, reason: {$live->reason})" : '') . '.');
            }
            $this->audit->record($actor, $tenant->id, 'suppression.created', 'suppression', $created->publicId, ['reason' => $created->reason, 'source' => 'manual']);
            return $created;
        });
    }

    public function get(Actor $actor, string $tenantPublicId, string $publicId): Suppression
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SUPPRESSIONS_READ);
        return $this->suppressions->find($publicId, $tenant->id) ?? throw Failure::notFound('suppression');
    }

    /**
     * Newest first. The search text finds an address exactly (by its hash: addresses are stored encrypted,
     * so a part of one cannot be searched), or a part of the note, the reason, the source or the id.
     *
     * @return Page<Suppression>
     */
    public function list(Actor $actor, string $tenantPublicId, ListQuery $query, ?string $reason = null): Page
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SUPPRESSIONS_READ);
        $filters = [];
        if ($reason !== null) {
            if (!in_array($reason, Suppression::REASONS, true)) {
                throw Failure::field('/reason', 'enum', 'Reason must be one of: ' . implode(', ', Suppression::REASONS) . '.');
            }
            $filters['reason'] = $reason;
        }
        if (str_contains($query->search, '@')) {
            $email = SuppressionRules::canonicalEmail($query->search);
            if ($email !== null) {
                $filters['email_hash'] = $this->hasher->email($email);
                $query = new ListQuery($query->state, $query->limit, $query->cursor, '');
            }
        }
        return $this->suppressions->list($query, $tenant->id, $filters);
    }

    /** @param array<string, mixed> $input */
    public function update(Actor $actor, string $tenantPublicId, string $publicId, ?int $version, array $input): Suppression
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SUPPRESSIONS_WRITE);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag) so a concurrent change is not overwritten.');
        }
        $clean = SuppressionRules::forUpdate($input);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId, $version, $clean): Suppression {
            $found = $this->suppressions->find($publicId, $tenant->id) ?? throw Failure::notFound('suppression');
            $current = $this->suppressions->lock($found->id) ?? throw Failure::notFound('suppression');
            if ($current->isDeleted()) {
                throw Failure::conflict('deleted', 'This suppression is released. Restore it before editing it.');
            }
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The suppression changed since version $version; it is at version {$current->version}. Load it again.");
            }
            $set = [];
            $detail = [];
            if (isset($clean['reason']) && $clean['reason'] !== $current->reason) {
                $set['reason'] = $clean['reason'];
                $detail['reason'] = ['from' => $current->reason, 'to' => $clean['reason']];
            }
            if (isset($clean['note']) && $clean['note'] !== $current->note) {
                $set['note'] = $clean['note'];
                $detail['note_changed'] = true;
            }
            if ($set === []) {
                return $current;
            }
            $this->suppressions->update($current->id, $version, $set) || throw Failure::preconditionFailed('The suppression changed while you saved. Load it again.');
            $this->audit->record($actor, $tenant->id, 'suppression.updated', 'suppression', $current->publicId, $detail);
            return $this->suppressions->byId($current->id) ?? throw Failure::notFound('suppression');
        });
    }

    /** Release the address: mail may reach it again. Repeating it is harmless. */
    public function delete(Actor $actor, string $tenantPublicId, string $publicId): Suppression
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SUPPRESSIONS_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): Suppression {
            $suppression = $this->suppressions->find($publicId, $tenant->id) ?? throw Failure::notFound('suppression');
            if ($suppression->isDeleted()) {
                return $suppression;
            }
            $this->suppressions->softDelete($suppression->id, $actor);
            $this->audit->record($actor, $tenant->id, 'suppression.deleted', 'suppression', $suppression->publicId, ['reason' => $suppression->reason]);
            return $this->suppressions->byId($suppression->id) ?? throw Failure::notFound('suppression');
        });
    }

    /** Suppress the address again, as it was. */
    public function restore(Actor $actor, string $tenantPublicId, string $publicId): Suppression
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SUPPRESSIONS_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): Suppression {
            $found = $this->suppressions->find($publicId, $tenant->id) ?? throw Failure::notFound('suppression');
            $suppression = $this->suppressions->lock($found->id) ?? throw Failure::notFound('suppression');
            if (!$suppression->isDeleted()) {
                throw Failure::conflict('not_deleted', 'This suppression is not released.');
            }
            if ($tenant->isInactive()) {
                throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore the tenant first.');
            }
            if ($this->suppressions->liveHashTaken($tenant->id, $suppression->emailHash, $suppression->id)) {
                throw Failure::conflict('restore_conflict', 'This address was suppressed again since it was released, so it is already suppressed. Edit that suppression instead.');
            }
            $this->suppressions->restore($suppression->id);
            $this->audit->record($actor, $tenant->id, 'suppression.restored', 'suppression', $suppression->publicId, ['reason' => $suppression->reason]);
            return $this->suppressions->byId($suppression->id) ?? throw Failure::notFound('suppression');
        });
    }

    /** @return array<string, mixed> */
    public function previewHardDelete(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SUPPRESSIONS_DELETE);
        $suppression = $this->suppressions->find($publicId, $tenant->id) ?? throw Failure::notFound('suppression');
        NotDeleted::refuse($suppression->isDeleted(), 'suppression');
        $plan = $this->plan($suppression);
        return $plan->toApi() + $this->tokens->issue($actor, $plan);
    }

    public function hardDelete(Actor $actor, string $tenantPublicId, string $publicId, ?string $token): void
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SUPPRESSIONS_DELETE);
        $this->db->transaction(function () use ($actor, $tenant, $publicId, $token): void {
            $found = $this->suppressions->find($publicId, $tenant->id) ?? throw Failure::notFound('suppression');
            $suppression = $this->suppressions->lock($found->id) ?? throw Failure::notFound('suppression');
            NotDeleted::refuse($suppression->isDeleted(), 'suppression');
            $plan = $this->plan($suppression);
            $this->tokens->consume($token, $actor, $plan);
            $this->suppressions->hardDelete($suppression->id);
            // The id and the reason only: the address goes with the row.
            $this->audit->record($actor, $tenant->id, 'suppression.erased', 'suppression', $suppression->publicId, ['reason' => $suppression->reason, 'source' => $suppression->source]);
        });
    }

    /** A suppression has no children: erasing it erases the address, which no audit event holds. */
    public function plan(Suppression $suppression): DeletionPlan
    {
        return (new DeletionPlan('suppression', $suppression->publicId, $suppression->name()))
            ->cascade('email_address', 1, 'The address itself, its lookup hash and this record, for good. Audit events keep only the suppression id and reason.');
    }

    /**
     * Import a CSV of addresses (SuppressionCsv). New addresses are suppressed with source "import"; addresses
     * the tenant already suppresses are left as they are; rows that cannot be read are skipped and reported.
     * One audit event records the counts.
     *
     * @param array<string, mixed> $input
     * @return array{added: int, already_suppressed: int, skipped: list<array{line: int, value: string, code: string, message: string}>, rows: int}
     */
    public function import(Actor $actor, string $tenantPublicId, array $input): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SUPPRESSIONS_WRITE);
        $clean = SuppressionRules::forImport($input);
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore it before importing suppressions.');
        }
        $parsed = SuppressionCsv::parse($clean['csv'], $clean['reason'], $clean['note']);
        return $this->db->transaction(function () use ($actor, $tenant, $parsed): array {
            $hashes = [];
            foreach ($parsed['rows'] as $row) {
                $hashes[$row['email']] = $this->hasher->email($row['email']);
            }
            $live = $this->suppressions->liveHashes($tenant->id, array_values($hashes));
            $added = 0;
            $already = 0;
            foreach ($parsed['rows'] as $row) {
                $hash = $hashes[$row['email']];
                if (isset($live[$hash]) || $this->suppressions->addUnlessLive($tenant->id, $row['email'], $hash, $row['reason'], 'import', $row['note'], $actor) === null) {
                    $already++;
                } else {
                    $added++;
                }
            }
            $report = ['added' => $added, 'already_suppressed' => $already, 'skipped' => $parsed['skipped'], 'rows' => $parsed['total']];
            $this->audit->record($actor, $tenant->id, 'suppressions.imported', 'tenant', $tenant->publicId, ['added' => $added, 'already_suppressed' => $already, 'skipped' => count($parsed['skipped']), 'rows' => $parsed['total']]);
            return $report;
        });
    }

    /**
     * The tenant's suppressions as CSV, oldest first; active ones unless $state says otherwise. Audited,
     * because the file holds the addresses in clear.
     *
     * @return array{filename: string, content_type: string, count: int, truncated: bool, csv: string}
     */
    public function export(Actor $actor, string $tenantPublicId, string $state = 'active'): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::SUPPRESSIONS_READ);
        if (!in_array($state, ListQuery::STATES, true)) {
            throw Failure::field('/state', 'enum', 'State must be one of: active, deleted, all.');
        }
        $rows = $this->suppressions->allOf($tenant->id, $state, self::EXPORT_MAX);
        $total = $this->suppressions->countOf($tenant->id, $state);
        $this->audit->record($actor, $tenant->id, 'suppressions.exported', 'tenant', $tenant->publicId, ['state' => $state, 'count' => count($rows)]);
        return [
            'filename' => 'suppressions-' . $tenant->publicId . '-' . $state . '-' . substr(str_replace([':', '-', ' '], '', $this->db->now()), 0, 8) . '.csv',
            'content_type' => 'text/csv; charset=utf-8',
            'count' => count($rows),
            'truncated' => $total > count($rows),
            'csv' => SuppressionCsv::export($rows),
        ];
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
