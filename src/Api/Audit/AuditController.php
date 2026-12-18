<?php

declare(strict_types=1);

namespace Mailkern\Api\Audit;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Audit\AuditEvent;
use Mailkern\Audit\AuditFilter;
use Mailkern\Audit\AuditLog;
use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\TenantRepository;

/**
 * The audit trail, read-only: operators read every tenant's, an API key its own tenant's, a member
 * the trail of each tenant where their role includes audit:read.
 */
final class AuditController
{
    public function __construct(private readonly AuditLog $audit, private readonly TenantRepository $tenants)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'audit_events.list' => $this->list(...),
            'audit_events.get' => $this->get(...),
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $query = $r->listQuery();
        $filter = AuditFilter::fromQuery($r->query);
        $tenantPublicId = isset($r->query['tenant']) && $r->query['tenant'] !== '' ? (string) $r->query['tenant'] : null;
        if ($r->actor->operator) {
            $tenantId = $tenantPublicId === null ? null : ($this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant'))->id;
            $page = $this->audit->list($query, $tenantId, true, $filter);
        } elseif ($r->actor->isApiKey()) {
            // A key reads its own tenant's trail; a parent's key may name one of its children (slice 12). Any
            // other tenant named is ignored, as before: a key cannot widen its view with ?tenant=.
            $child = $tenantPublicId === null ? null : $this->tenants->find($tenantPublicId);
            $tenantId = $child !== null && $r->actor->reachesAsParent($child->id) ? $child->id : $r->actor->tenantId;
            $page = $this->audit->list($query, $tenantId, false, $filter);
        } else {
            // A member reads one tenant's trail at a time, and only where their role includes audit:read.
            if ($tenantPublicId === null) {
                throw Failure::field('/tenant', 'required', 'Name the tenant whose audit log you want to read.');
            }
            $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
            Access::requireTenant($r->actor, $tenant->id, 'tenant');
            Access::requireScope($r->actor, Scope::AUDIT_READ, $tenant->id);
            $page = $this->audit->list($query, $tenant->id, false, $filter);
        }
        return new ApiResult(200, ['data' => array_map(static fn (AuditEvent $e): array => $e->toApi(), $page->items), 'next_cursor' => $page->nextCursor]);
    }

    private function get(ApiRequest $r): ApiResult
    {
        if ($r->actor->operator) {
            $event = $this->audit->find($r->param('event'), null, true) ?? throw Failure::notFound('audit event');
            return new ApiResult(200, $event->toApi());
        }
        // A key or a member sees an event of a tenant they reach (a parent's key: its children too) with audit:read;
        // every other event does not exist for them.
        $event = $this->audit->find($r->param('event'), null, true);
        $tenant = $event?->tenantPublicId === null ? null : $this->tenants->find($event->tenantPublicId);
        if ($event === null || $tenant === null || !$r->actor->reachesTenant($tenant->id) || !$r->actor->hasScope(Scope::AUDIT_READ, $tenant->id)) {
            throw Failure::notFound('audit event');
        }
        return new ApiResult(200, $event->toApi());
    }
}
