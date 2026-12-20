<?php

declare(strict_types=1);

namespace Mailkern\Audit;

use Mailkern\Db\Connection;
use Mailkern\Db\ListQuery;
use Mailkern\Db\Page;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Ids;
use Mailkern\Kernel\Json;
use Mailkern\MailServer\MailChangeRecorder;
use Mailkern\Tenancy\Actor;

/**
 * Writes and reads the audit trail. Services call record() inside the transaction of the change, so a
 * change and its audit event commit or fail together.
 */
final class AuditLog
{
    public const string PREFIX = 'aud';

    /**
     * @param ?MailChangeRecorder $mailChanges the mail server's change feed (#1548): told of every action, in its
     *        transaction, so a change mk-mail caches an answer about is in the feed with it
     */
    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly ?MailChangeRecorder $mailChanges = null,
    ) {
    }

    /** @param array<string, mixed> $detail */
    public function record(Actor $actor, ?int $tenantId, string $action, string $targetType, string $targetPublicId, array $detail = []): void
    {
        $this->db->insert('audit_events', [
            'public_id' => Ids::make(self::PREFIX, $this->clock->now()),
            'tenant_id' => $tenantId,
            'actor_type' => $actor->recordType(),
            'actor_id' => $actor->id,
            // A parent's key or person acting in a child (slice 12) is not named in the child's trail.
            'actor_label' => $actor->labelIn($tenantId),
            'action' => $action,
            'target_type' => $targetType,
            'target_public_id' => $targetPublicId,
            'ip' => $actor->ip,
            'detail' => Json::encode((object) $detail),
            'created_at' => $this->db->now(),
        ]);
        $this->mailChanges?->changed($tenantId, $action, $targetType, $targetPublicId, $detail);
    }

    /**
     * Newest first. $tenantId null with $allTenants true lists everything (operators). The search text matches
     * the record (its id, or the start of one), the action, the record's type and who did it (work item #709).
     *
     * @return Page<AuditEvent>
     */
    public function list(ListQuery $query, ?int $tenantId, bool $allTenants, ?AuditFilter $filter = null): Page
    {
        $filter ??= new AuditFilter();
        $like = static fn (string $text): string => '%' . addcslashes($text, '%_\\') . '%';
        $where = [];
        $params = [];
        if (!$allTenants || $tenantId !== null) {
            $where[] = 'e.tenant_id = ?';
            $params[] = $tenantId ?? 0;
        }
        if ($filter->action !== null) {
            // "api_key.created" is one action; "api_key" is the family of every api_key.* action.
            if (str_contains($filter->action, '.')) {
                $where[] = 'e.action = ?';
                $params[] = $filter->action;
            } else {
                $where[] = 'e.action LIKE ?';
                $params[] = addcslashes($filter->action, '%_\\') . '.%';
            }
        }
        if ($filter->actor !== null) {
            $where[] = 'e.actor_label LIKE ?';
            $params[] = $like($filter->actor);
        }
        if ($filter->since !== null) {
            $where[] = 'e.created_at >= ?';
            $params[] = $filter->since;
        }
        if ($filter->until !== null) {
            $where[] = 'e.created_at < ?';
            $params[] = $filter->until;
        }
        if ($query->search !== '') {
            $where[] = '(e.target_public_id LIKE ? OR e.action LIKE ? OR e.target_type LIKE ? OR e.actor_label LIKE ?)';
            $params[] = addcslashes($query->search, '%_\\') . '%';
            $params[] = $like($query->search);
            $params[] = $like($query->search);
            $params[] = $like($query->search);
        }
        if ($query->cursor !== null) {
            $where[] = 'e.public_id < ?';
            $params[] = $query->cursor;
        }
        $rows = $this->db->rows(
            'SELECT e.*, t.public_id AS tenant_public_id, t.name AS tenant_name FROM audit_events e LEFT JOIN tenants t ON t.id = e.tenant_id'
            . ($where === [] ? '' : ' WHERE ' . implode(' AND ', $where))
            . ' ORDER BY e.public_id DESC LIMIT ' . ($query->limit + 1),
            $params,
        );
        $next = null;
        if (count($rows) > $query->limit) {
            array_pop($rows);
            $next = (string) $rows[count($rows) - 1]['public_id'];
        }
        return new Page(array_map(static fn (array $r): AuditEvent => AuditEvent::fromRow($r), $rows), $next);
    }

    public function find(string $publicId, ?int $tenantId, bool $allTenants): ?AuditEvent
    {
        $row = $this->db->row(
            'SELECT e.*, t.public_id AS tenant_public_id, t.name AS tenant_name FROM audit_events e LEFT JOIN tenants t ON t.id = e.tenant_id WHERE e.public_id = ?'
            . ($allTenants ? '' : ' AND e.tenant_id = ?'),
            $allTenants ? [$publicId] : [$publicId, $tenantId ?? 0],
        );
        return $row === null ? null : AuditEvent::fromRow($row);
    }

    public function countByActor(string $actorType, int $actorId): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM audit_events WHERE actor_type = ? AND actor_id = ?', [$actorType, $actorId]);
    }

    /** The detach rule for the audit trail: the actor's id goes, its label stays. */
    public function detachActor(string $actorType, int $actorId): void
    {
        $this->db->execute('UPDATE audit_events SET actor_id = NULL WHERE actor_type = ? AND actor_id = ?', [$actorType, $actorId]);
    }
}
