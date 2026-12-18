<?php

declare(strict_types=1);

namespace Mailkern\Api\Suppressions;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Suppressions\Suppression;
use Mailkern\Suppressions\SuppressionService;

/**
 * The suppressions.* operations, nested under their tenant. Export answers JSON with the CSV inside, so the
 * HTTP API and the MCP tool give the same thing; the admin UI turns it into a file download.
 */
final class SuppressionController
{
    public function __construct(private readonly SuppressionService $suppressions)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'suppressions.list' => $this->list(...),
            'suppressions.create' => $this->create(...),
            'suppressions.get' => $this->get(...),
            'suppressions.update' => $this->update(...),
            'suppressions.delete' => $this->delete(...),
            'suppressions.restore' => $this->restore(...),
            'suppressions.permanent_delete_preview' => $this->preview(...),
            'suppressions.delete_permanently' => $this->deletePermanently(...),
            'suppressions.import' => $this->import(...),
            'suppressions.export' => $this->export(...),
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $tenant = $r->param('tenant');
        $reason = isset($r->query['reason']) && is_string($r->query['reason']) && $r->query['reason'] !== '' ? $r->query['reason'] : null;
        $page = $this->suppressions->list($r->actor, $tenant, $r->listQuery(), $reason);
        return new ApiResult(200, [
            'data' => array_map(static fn (Suppression $s): array => $s->toApi($tenant), $page->items),
            'next_cursor' => $page->nextCursor,
        ]);
    }

    private function create(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->suppressions->create($r->actor, $r->param('tenant'), $r->body)->toApi($r->param('tenant')), 201);
    }

    private function get(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->suppressions->get($r->actor, $r->param('tenant'), $r->param('suppression'))->toApi($r->param('tenant')));
    }

    private function update(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->suppressions->update($r->actor, $r->param('tenant'), $r->param('suppression'), $r->ifMatchVersion(), $r->body)->toApi($r->param('tenant')));
    }

    private function delete(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->suppressions->delete($r->actor, $r->param('tenant'), $r->param('suppression'))->toApi($r->param('tenant')));
    }

    private function restore(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->suppressions->restore($r->actor, $r->param('tenant'), $r->param('suppression'))->toApi($r->param('tenant')));
    }

    private function preview(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, $this->suppressions->previewHardDelete($r->actor, $r->param('tenant'), $r->param('suppression')));
    }

    private function deletePermanently(ApiRequest $r): ApiResult
    {
        $this->suppressions->hardDelete($r->actor, $r->param('tenant'), $r->param('suppression'), $r->confirmToken());
        return new ApiResult(204, null);
    }

    private function import(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, $this->suppressions->import($r->actor, $r->param('tenant'), $r->body));
    }

    private function export(ApiRequest $r): ApiResult
    {
        $state = isset($r->query['state']) && is_string($r->query['state']) && $r->query['state'] !== '' ? $r->query['state'] : 'active';
        return new ApiResult(200, $this->suppressions->export($r->actor, $r->param('tenant'), $state));
    }
}
