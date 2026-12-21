<?php

declare(strict_types=1);

namespace Mailkern\Api\Tenants;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantService;

/** The tenants.* operations. */
final class TenantController
{
    public function __construct(private readonly TenantService $tenants)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'tenants.list' => $this->list(...),
            'tenants.create' => $this->create(...),
            'tenants.get' => $this->get(...),
            'tenants.update' => $this->update(...),
            'tenants.delete' => $this->delete(...),
            'tenants.restore' => $this->restore(...),
            'tenants.permanent_delete_preview' => $this->preview(...),
            'tenants.delete_permanently' => $this->deletePermanently(...),
            // #1550: the owners' default mailbox quota
            'tenants.mail_defaults_get' => fn (ApiRequest $r): ApiResult => ApiResult::resource($this->tenants->mailDefaults($r->actor, $r->param('tenant'))->toApi()),
            'tenants.mail_defaults_update' => fn (ApiRequest $r): ApiResult => ApiResult::resource($this->tenants->setMailDefaults($r->actor, $r->param('tenant'), $r->body)->toApi()),
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $page = $this->tenants->list($r->actor, $r->listQuery());
        return new ApiResult(200, ['data' => array_map(static fn (Tenant $t): array => $t->toApi(true), $page->items), 'next_cursor' => $page->nextCursor]);
    }

    private function create(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->tenants->create($r->actor, $r->body)->toApi(true), 201);
    }

    private function get(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->tenants->get($r->actor, $r->param('tenant'))->toApi(true));
    }

    private function update(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->tenants->update($r->actor, $r->param('tenant'), $r->ifMatchVersion(), $r->body)->toApi(true));
    }

    private function delete(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->tenants->delete($r->actor, $r->param('tenant'))->toApi(true));
    }

    private function restore(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->tenants->restore($r->actor, $r->param('tenant'))->toApi(true));
    }

    private function preview(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, $this->tenants->previewHardDelete($r->actor, $r->param('tenant')));
    }

    private function deletePermanently(ApiRequest $r): ApiResult
    {
        $this->tenants->hardDelete($r->actor, $r->param('tenant'), $r->confirmToken());
        return new ApiResult(204, null);
    }
}
