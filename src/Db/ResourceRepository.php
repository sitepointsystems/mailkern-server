<?php

declare(strict_types=1);

namespace Mailkern\Db;

use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Ids;
use Mailkern\Tenancy\Actor;

/**
 * The SQL every resource table shares (docs/PLAN.md section 4, "Rows"): create with the common
 * columns, find by public id, list newest first with the state filter and a cursor, update with a
 * version check, soft delete, restore and hard delete. Tenant-owned resources pass the tenant id to
 * every call, so a query can never cross tenants by accident.
 *
 * @template T of object
 */
abstract class ResourceRepository
{
    public function __construct(protected readonly Connection $db, protected readonly Clock $clock)
    {
    }

    abstract protected function table(): string;

    abstract protected function prefix(): string;

    /** Whether rows belong to a tenant (filtered on tenant_id). */
    abstract protected function tenantScoped(): bool;

    /** @return list<string> columns the search text is matched against */
    abstract protected function searchColumns(): array;

    /**
     * @param array<string, mixed> $row
     * @return T
     */
    abstract protected function hydrate(array $row): object;

    /**
     * What reads select from: the table, or a derived table that joins what the record shows (its
     * columns keep their names, so the shared WHERE clauses work unchanged).
     */
    protected function source(): string
    {
        return '`' . $this->table() . '`';
    }

    /**
     * @param array<string, mixed> $columns the resource's own columns
     * @return T
     */
    public function create(array $columns, Actor $actor, ?int $tenantId = null): object
    {
        $now = $this->db->now();
        $row = [
            'public_id' => Ids::make($this->prefix(), $this->clock->now()),
            'version' => 1,
            'created_at' => $now,
            'created_by_type' => $actor->recordType(),
            'created_by_id' => $actor->id,
            // A new child tenant has no id yet and nobody but operators is in it: labelIn(0) names operators, and
            // masks the parent's key or person who made it (slice 12).
            'created_by_label' => $this->tenantScoped() ? $actor->labelIn($tenantId) : ($this->table() === 'tenants' && ($columns['parent_tenant_id'] ?? null) !== null ? $actor->labelIn(0) : $actor->label),
            'updated_at' => $now,
        ] + $columns;
        if ($this->tenantScoped()) {
            $row['tenant_id'] = $tenantId ?? throw new \LogicException('A tenant-owned row needs a tenant id.');
        }
        $id = $this->db->insert($this->table(), $row);
        return $this->hydrate($this->rowById($id, forUpdate: false) ?? throw new \LogicException('Inserted row not found.'));
    }

    /** @return T|null soft-deleted rows included */
    public function find(string $publicId, ?int $tenantId = null): ?object
    {
        $row = $this->db->row(
            "SELECT * FROM {$this->source()} WHERE public_id = ?" . $this->tenantClause($tenantId),
            array_merge([$publicId], $this->tenantParams($tenantId)),
        );
        return $row === null ? null : $this->hydrate($row);
    }

    /**
     * The row, locked for the rest of the transaction.
     *
     * @return T|null
     */
    public function lock(int $id): ?object
    {
        $row = $this->rowById($id, forUpdate: true);
        return $row === null ? null : $this->hydrate($row);
    }

    /**
     * @param array<string, mixed> $filters column => value, ANDed
     * @param array<string, mixed> $searchExact column => value that the search also matches exactly, ORed with the
     *        search columns (a recipient by the keyed hash of an address searched for)
     * @return Page<T>
     */
    public function list(ListQuery $query, ?int $tenantId = null, array $filters = [], array $searchExact = []): Page
    {
        $where = ['1 = 1'];
        $params = [];
        if ($this->tenantScoped()) {
            $where[] = 'tenant_id = ?';
            $params[] = $tenantId ?? throw new \LogicException('A tenant-owned list needs a tenant id.');
        }
        $where[] = match ($query->state) {
            'active' => 'deleted_at IS NULL',
            'deleted' => 'deleted_at IS NOT NULL',
            default => '1 = 1',
        };
        foreach ($filters as $column => $value) {
            $where[] = "`$column` = ?";
            $params[] = $value;
        }
        if ($query->search !== '') {
            $like = '%' . addcslashes($query->search, '%_\\') . '%';
            $where[] = '(' . implode(' OR ', [
                ...array_map(static fn (string $c): string => "`$c` LIKE ?", $this->searchColumns()),
                ...array_map(static fn (string $c): string => "`$c` = ?", array_keys($searchExact)),
            ]) . ')';
            foreach ($this->searchColumns() as $ignored) {
                $params[] = $like;
            }
            foreach ($searchExact as $value) {
                $params[] = $value;
            }
        }
        if ($query->cursor !== null) {
            $where[] = 'public_id < ?';
            $params[] = $query->cursor;
        }
        $rows = $this->db->rows(
            "SELECT * FROM {$this->source()} WHERE " . implode(' AND ', $where) . ' ORDER BY public_id DESC LIMIT ' . ($query->limit + 1),
            $params,
        );
        $next = null;
        if (count($rows) > $query->limit) {
            array_pop($rows);
            $next = (string) $rows[count($rows) - 1]['public_id'];
        }
        return new Page(array_map(fn (array $r): object => $this->hydrate($r), $rows), $next);
    }

    /**
     * Change columns when the stored version is still $version; returns false when it moved on.
     *
     * @param array<string, mixed> $set
     */
    public function update(int $id, int $version, array $set): bool
    {
        $set['version'] = $version + 1;
        $set['updated_at'] = $this->db->now();
        return $this->db->update($this->table(), $set, ['id' => $id, 'version' => $version]) === 1;
    }

    public function softDelete(int $id, Actor $actor): void
    {
        $now = $this->db->now();
        $this->db->execute(
            "UPDATE `{$this->table()}` SET deleted_at = ?, deleted_by_type = ?, deleted_by_id = ?, deleted_by_label = ?, updated_at = ?, version = version + 1 WHERE id = ? AND deleted_at IS NULL",
            [$now, $actor->recordType(), $actor->id, $actor->labelIn($this->owningTenant($id)), $now, $id],
        );
    }

    /**
     * The tenant a row is a record of, for naming who changed it (Actor::labelIn): its tenant_id, or a tenant
     * row itself; null for rows of no tenant (users).
     */
    private function owningTenant(int $id): ?int
    {
        if ($this->tenantScoped()) {
            $tenantId = $this->db->value("SELECT tenant_id FROM `{$this->table()}` WHERE id = ?", [$id]);
            return $tenantId === null || $tenantId === false ? null : (int) $tenantId;
        }
        return $this->table() === 'tenants' ? $id : null;
    }

    public function restore(int $id): void
    {
        $this->db->execute(
            "UPDATE `{$this->table()}` SET deleted_at = NULL, deleted_by_type = NULL, deleted_by_id = NULL, deleted_by_label = NULL, updated_at = ?, version = version + 1 WHERE id = ? AND deleted_at IS NOT NULL",
            [$this->db->now(), $id],
        );
    }

    public function hardDelete(int $id): void
    {
        $this->db->execute("DELETE FROM `{$this->table()}` WHERE id = ?", [$id]);
    }

    /** Rows created or deleted by an actor, for the preview of erasing that actor. */
    public function countRecordedBy(string $actorType, int $actorId): int
    {
        return (int) $this->db->value(
            "SELECT COUNT(*) FROM `{$this->table()}` WHERE (created_by_type = ? AND created_by_id = ?) OR (deleted_by_type = ? AND deleted_by_id = ?)",
            [$actorType, $actorId, $actorType, $actorId],
        );
    }

    /** The detach rule: the actor's id goes, its label stays. */
    public function detachActor(string $actorType, int $actorId): void
    {
        $this->db->execute("UPDATE `{$this->table()}` SET created_by_id = NULL WHERE created_by_type = ? AND created_by_id = ?", [$actorType, $actorId]);
        $this->db->execute("UPDATE `{$this->table()}` SET deleted_by_id = NULL WHERE deleted_by_type = ? AND deleted_by_id = ?", [$actorType, $actorId]);
    }

    /** @return array<string, mixed>|null */
    private function rowById(int $id, bool $forUpdate): ?array
    {
        if ($forUpdate) {
            // Lock the row in its own table, then read it through the source (which may join).
            $this->db->row("SELECT id FROM `{$this->table()}` WHERE id = ? FOR UPDATE", [$id]);
        }
        return $this->db->row("SELECT * FROM {$this->source()} WHERE id = ?", [$id]);
    }

    private function tenantClause(?int $tenantId): string
    {
        return $this->tenantScoped() && $tenantId !== null ? ' AND tenant_id = ?' : '';
    }

    /** @return list<int> */
    private function tenantParams(?int $tenantId): array
    {
        return $this->tenantScoped() && $tenantId !== null ? [$tenantId] : [];
    }
}
