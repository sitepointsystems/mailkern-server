<?php

declare(strict_types=1);

namespace Mailkern\Deletion;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\ResourceRepository;

/**
 * Every place that records who did something: the created_by / deleted_by columns of each resource
 * table and the actor of audit events. Erasing a user or an API key detaches it from all of them: the
 * id becomes NULL and the label stays, so the history still says who it was.
 */
final class ActorReferences
{
    /** @param list<ResourceRepository<object>> $repositories */
    public function __construct(private readonly array $repositories, private readonly AuditLog $audit)
    {
    }

    public function addTo(DeletionPlan $plan, string $actorType, int $actorId): void
    {
        $records = 0;
        foreach ($this->repositories as $repository) {
            $records += $repository->countRecordedBy($actorType, $actorId);
        }
        $plan->detach('audit_event', $this->audit->countByActor($actorType, $actorId), 'Audit events by it keep its name as a label');
        $plan->detach('record', $records, 'Records it created or deleted keep its name as a label');
    }

    public function detach(string $actorType, int $actorId): void
    {
        foreach ($this->repositories as $repository) {
            $repository->detachActor($actorType, $actorId);
        }
        $this->audit->detachActor($actorType, $actorId);
    }
}
