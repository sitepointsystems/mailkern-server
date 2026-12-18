<?php

declare(strict_types=1);

namespace Mailkern\Api\Members;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Memberships\Membership;
use Mailkern\Memberships\MembershipService;

/** The members.* operations: a tenant's memberships, nested under the tenant. */
final class MembershipController
{
    public function __construct(private readonly MembershipService $members)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'members.list' => $this->list(...),
            'members.create' => $this->create(...),
            'members.get' => $this->get(...),
            'members.update' => $this->update(...),
            'members.delete' => $this->delete(...),
            'members.restore' => $this->restore(...),
            'members.initial_password' => $this->initialPassword(...),
            'members.permanent_delete_preview' => $this->preview(...),
            'members.delete_permanently' => $this->deletePermanently(...),
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $tenant = $r->param('tenant');
        $page = $this->members->list($r->actor, $tenant, $r->listQuery());
        return new ApiResult(200, ['data' => array_map(static fn (Membership $m): array => $m->toApi($tenant), $page->items), 'next_cursor' => $page->nextCursor]);
    }

    private function create(ApiRequest $r): ApiResult
    {
        $member = $this->members->add($r->actor, $r->param('tenant'), $r->body)->toApi($r->param('tenant'));
        return new ApiResult(201, $member, ['ETag' => '"v' . $member['version'] . '"']);
    }

    private function initialPassword(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, $this->members->newInitialPassword($r->actor, $r->param('tenant'), $r->param('member'))->toApi($r->param('tenant')));
    }

    private function get(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->members->get($r->actor, $r->param('tenant'), $r->param('member'))->toApi($r->param('tenant')));
    }

    private function update(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->members->update($r->actor, $r->param('tenant'), $r->param('member'), $r->ifMatchVersion(), $r->body)->toApi($r->param('tenant')));
    }

    private function delete(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->members->delete($r->actor, $r->param('tenant'), $r->param('member'))->toApi($r->param('tenant')));
    }

    private function restore(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->members->restore($r->actor, $r->param('tenant'), $r->param('member'))->toApi($r->param('tenant')));
    }

    private function preview(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, $this->members->previewHardDelete($r->actor, $r->param('tenant'), $r->param('member')));
    }

    private function deletePermanently(ApiRequest $r): ApiResult
    {
        $this->members->hardDelete($r->actor, $r->param('tenant'), $r->param('member'), $r->confirmToken());
        return new ApiResult(204, null);
    }
}
