<?php

declare(strict_types=1);

namespace Mailkern\Api\Notices;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Notices\Notice;
use Mailkern\Notices\NoticeService;

/**
 * The notices.* operations (work item #304), nested under their tenant: list, get and dismiss. Notices are made
 * by Mailkern only; nothing creates, edits or deletes one through the API.
 */
final class NoticeController
{
    public function __construct(private readonly NoticeService $notices)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'notices.list' => $this->list(...),
            'notices.get' => $this->get(...),
            'notices.dismiss' => $this->dismiss(...),
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $tenant = $r->param('tenant');
        // The list's own state filter takes Notice::STATES, not the active/deleted tabs of other lists.
        $state = isset($r->query['state']) && is_string($r->query['state']) && $r->query['state'] !== '' ? $r->query['state'] : null;
        $page = $this->notices->list($r->actor, $tenant, \Mailkern\Db\ListQuery::fromArray(array_diff_key($r->query, ['state' => true])), $state);
        return new ApiResult(200, [
            'data' => array_map(static fn (Notice $n): array => $n->toApi($tenant), $page->items),
            'next_cursor' => $page->nextCursor,
        ]);
    }

    private function get(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, $this->notices->get($r->actor, $r->param('tenant'), $r->param('notice'))->toApi($r->param('tenant')));
    }

    private function dismiss(ApiRequest $r): ApiResult
    {
        return new ApiResult(200, $this->notices->dismiss($r->actor, $r->param('tenant'), $r->param('notice'))->toApi($r->param('tenant')));
    }
}
