<?php

declare(strict_types=1);

namespace Mailkern\Api\SesConnections;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\SesConnections\SesConnection;
use Mailkern\SesConnections\SesConnectionService;

/** The ses_connections.* operations, nested under their tenant. */
final class SesConnectionController
{
    public function __construct(private readonly SesConnectionService $connections)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'ses_connections.list' => $this->list(...),
            'ses_connections.create' => $this->create(...),
            'ses_connections.get' => $this->get(...),
            'ses_connections.update' => $this->update(...),
            'ses_connections.delete' => $this->delete(...),
            'ses_connections.restore' => $this->restore(...),
            'ses_connections.check' => $this->check(...),
            'ses_connections.subscribe_feedback' => $this->subscribeFeedback(...),
            'ses_connections.permanent_delete_preview' => $this->preview(...),
            'ses_connections.delete_permanently' => $this->deletePermanently(...),
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $tenant = $r->param('tenant');
        $page = $this->connections->list($r->actor, $tenant, $r->listQuery());
        $here = $this->connections->here();
        return new ApiResult(200, ['data' => array_map(static fn (SesConnection $c): array => $c->toApi($tenant, $here), $page->items), 'next_cursor' => $page->nextCursor]);
    }

    private function create(ApiRequest $r): ApiResult
    {
        $connection = $this->connections->create($r->actor, $r->param('tenant'), $r->body)->toApi($r->param('tenant'), $this->connections->here());
        return new ApiResult(201, $connection, ['ETag' => '"v' . $connection['version'] . '"']);
    }

    private function get(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->connections->get($r->actor, $r->param('tenant'), $r->param('connection'))->toApi($r->param('tenant'), $this->connections->here()));
    }

    private function update(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->connections->update($r->actor, $r->param('tenant'), $r->param('connection'), $r->ifMatchVersion(), $r->body)->toApi($r->param('tenant'), $this->connections->here()));
    }

    private function delete(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->connections->delete($r->actor, $r->param('tenant'), $r->param('connection'))->toApi($r->param('tenant'), $this->connections->here()));
    }

    private function restore(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->connections->restore($r->actor, $r->param('tenant'), $r->param('connection'))->toApi($r->param('tenant'), $this->connections->here()));
    }

    private function check(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->connections->check($r->actor, $r->param('tenant'), $r->param('connection'))->toApi($r->param('tenant'), $this->connections->here()));
    }

    private function subscribeFeedback(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->connections->subscribeFeedback($r->actor, $r->param('tenant'), $r->param('connection'))->toApi($r->param('tenant'), $this->connections->here()));
    }

    private function preview(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, $this->connections->previewHardDelete($r->actor, $r->param('tenant'), $r->param('connection')));
    }

    private function deletePermanently(ApiRequest $r): ApiResult
    {
        $this->connections->hardDelete($r->actor, $r->param('tenant'), $r->param('connection'), $r->confirmToken());
        return new ApiResult(204, null);
    }
}
