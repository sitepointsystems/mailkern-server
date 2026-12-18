<?php

declare(strict_types=1);

namespace Mailkern\Api\Tenants;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantService;

/**
 * The child_tenants.* operations (slice 12): a parent tenant's children under /v1/tenants/{tenant}/children,
 * for the parent's API keys with the tenants scopes, its members by role, and operators. The answers show the
 * parent: whoever reaches them is the parent or an operator.
 */
final class ChildTenantController
{
    public function __construct(private readonly TenantService $tenants)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'child_tenants.list' => function (ApiRequest $r): ApiResult {
                $page = $this->tenants->listChildren($r->actor, $r->param('tenant'), $r->listQuery());
                return new ApiResult(200, ['data' => array_map(static fn (Tenant $t): array => $t->toApi(true), $page->items), 'next_cursor' => $page->nextCursor]);
            },
            'child_tenants.create' => fn (ApiRequest $r): ApiResult => ApiResult::resource($this->tenants->createChild($r->actor, $r->param('tenant'), $r->body)->toApi(true), 201),
            'child_tenants.get' => fn (ApiRequest $r): ApiResult => ApiResult::resource($this->tenants->getChild($r->actor, $r->param('tenant'), $r->param('child'))->toApi(true)),
            'child_tenants.update' => fn (ApiRequest $r): ApiResult => ApiResult::resource($this->tenants->updateChild($r->actor, $r->param('tenant'), $r->param('child'), $r->ifMatchVersion(), $r->body)->toApi(true)),
            'child_tenants.delete' => fn (ApiRequest $r): ApiResult => ApiResult::resource($this->tenants->deleteChild($r->actor, $r->param('tenant'), $r->param('child'))->toApi(true)),
            'child_tenants.restore' => fn (ApiRequest $r): ApiResult => ApiResult::resource($this->tenants->restoreChild($r->actor, $r->param('tenant'), $r->param('child'))->toApi(true)),
            'child_tenants.permanent_delete_preview' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->tenants->previewChildHardDelete($r->actor, $r->param('tenant'), $r->param('child'))),
            'child_tenants.delete_permanently' => function (ApiRequest $r): ApiResult {
                $this->tenants->hardDeleteChild($r->actor, $r->param('tenant'), $r->param('child'), $r->confirmToken());
                return new ApiResult(204, null);
            },
        ];
    }
}
