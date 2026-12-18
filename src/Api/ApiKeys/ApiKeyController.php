<?php

declare(strict_types=1);

namespace Mailkern\Api\ApiKeys;

use Mailkern\ApiKeys\ApiKey;
use Mailkern\ApiKeys\ApiKeyService;
use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;

/** The api_keys.* operations, nested under their tenant. */
final class ApiKeyController
{
    public function __construct(private readonly ApiKeyService $keys)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'api_keys.list' => $this->list(...),
            'api_keys.create' => $this->create(...),
            'api_keys.get' => $this->get(...),
            'api_keys.update' => $this->update(...),
            'api_keys.delete' => $this->delete(...),
            'api_keys.restore' => $this->restore(...),
            'api_keys.permanent_delete_preview' => $this->preview(...),
            'api_keys.delete_permanently' => $this->deletePermanently(...),
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $tenant = $r->param('tenant');
        $page = $this->keys->list($r->actor, $tenant, $r->listQuery());
        return new ApiResult(200, ['data' => array_map(static fn (ApiKey $k): array => $k->toApi($tenant), $page->items), 'next_cursor' => $page->nextCursor]);
    }

    private function create(ApiRequest $r): ApiResult
    {
        $created = $this->keys->create($r->actor, $r->param('tenant'), $r->body);
        $key = $created['key']->toApi($created['tenant']->publicId);
        return new ApiResult(201, ['api_key' => $key, 'secret' => $created['secret']], ['ETag' => '"v' . $key['version'] . '"']);
    }

    private function get(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->keys->get($r->actor, $r->param('tenant'), $r->param('key'))->toApi($r->param('tenant')));
    }

    private function update(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->keys->update($r->actor, $r->param('tenant'), $r->param('key'), $r->ifMatchVersion(), $r->body)->toApi($r->param('tenant')));
    }

    private function delete(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->keys->delete($r->actor, $r->param('tenant'), $r->param('key'))->toApi($r->param('tenant')));
    }

    private function restore(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->keys->restore($r->actor, $r->param('tenant'), $r->param('key'))->toApi($r->param('tenant')));
    }

    private function preview(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, $this->keys->previewHardDelete($r->actor, $r->param('tenant'), $r->param('key')));
    }

    private function deletePermanently(ApiRequest $r): ApiResult
    {
        $this->keys->hardDelete($r->actor, $r->param('tenant'), $r->param('key'), $r->confirmToken());
        return new ApiResult(204, null);
    }
}
