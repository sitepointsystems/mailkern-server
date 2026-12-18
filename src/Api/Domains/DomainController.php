<?php

declare(strict_types=1);

namespace Mailkern\Api\Domains;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Domains\Domain;
use Mailkern\Domains\DomainService;

/** The domains.* operations, nested under their tenant. Every domain comes with its DNS records. */
final class DomainController
{
    public function __construct(private readonly DomainService $domains)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'domains.list' => $this->list(...),
            'domains.create' => $this->create(...),
            'domains.get' => $this->get(...),
            'domains.update' => $this->update(...),
            'domains.delete' => $this->delete(...),
            'domains.restore' => $this->restore(...),
            'domains.check' => $this->check(...),
            'domains.permanent_delete_preview' => $this->preview(...),
            'domains.delete_permanently' => $this->deletePermanently(...),
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $tenant = $r->param('tenant');
        $page = $this->domains->list($r->actor, $tenant, $r->listQuery());
        $records = $this->domains->recordsOf($page->items);
        return new ApiResult(200, [
            'data' => array_map(static fn (Domain $d): array => $d->toApi($tenant, $records[$d->id] ?? []), $page->items),
            'next_cursor' => $page->nextCursor,
        ]);
    }

    private function create(ApiRequest $r): ApiResult
    {
        $domain = $this->show($r, $this->domains->create($r->actor, $r->param('tenant'), $r->body));
        return new ApiResult(201, $domain, ['ETag' => '"v' . $domain['version'] . '"']);
    }

    private function get(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->show($r, $this->domains->get($r->actor, $r->param('tenant'), $r->param('domain'))));
    }

    private function update(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->show($r, $this->domains->update($r->actor, $r->param('tenant'), $r->param('domain'), $r->ifMatchVersion(), $r->body)));
    }

    private function delete(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->show($r, $this->domains->delete($r->actor, $r->param('tenant'), $r->param('domain'))));
    }

    private function restore(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->show($r, $this->domains->restore($r->actor, $r->param('tenant'), $r->param('domain'))));
    }

    private function check(ApiRequest $r): ApiResult
    {
        return ApiResult::resource($this->show($r, $this->domains->check($r->actor, $r->param('tenant'), $r->param('domain'))));
    }

    private function preview(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, $this->domains->previewHardDelete($r->actor, $r->param('tenant'), $r->param('domain')));
    }

    private function deletePermanently(ApiRequest $r): ApiResult
    {
        $this->domains->hardDelete($r->actor, $r->param('tenant'), $r->param('domain'), $r->confirmToken());
        return new ApiResult(204, null);
    }

    /** @return array<string, mixed> */
    private function show(ApiRequest $r, Domain $domain): array
    {
        return $domain->toApi($r->param('tenant'), $this->domains->records($domain));
    }
}
