<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\SharedMailboxRecord;
use Mailkern\MailServer\SharedMailboxService;

/** The shared_mailboxes.* operations (M8.2b), nested under their tenant. */
final class SharedMailboxController
{
    public function __construct(private readonly SharedMailboxService $shared)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'shared_mailboxes.list' => $this->list(...),
            'shared_mailboxes.create' => $this->create(...),
            'shared_mailboxes.get' => fn (ApiRequest $r): ApiResult => $this->show($r, $this->shared->get($r->actor, $r->param('tenant'), $r->param('shared_mailbox'))),
            'shared_mailboxes.update' => fn (ApiRequest $r): ApiResult => $this->show($r, $this->shared->update($r->actor, $r->param('tenant'), $r->param('shared_mailbox'), $r->ifMatchVersion(), $r->body)),
            'shared_mailboxes.add_member' => fn (ApiRequest $r): ApiResult => $this->show($r, $this->shared->addMember($r->actor, $r->param('tenant'), $r->param('shared_mailbox'), is_string($r->body['mailbox'] ?? null) ? $r->body['mailbox'] : '')),
            'shared_mailboxes.remove_member' => fn (ApiRequest $r): ApiResult => $this->show($r, $this->shared->removeMember($r->actor, $r->param('tenant'), $r->param('shared_mailbox'), $r->param('member'))),
            'shared_mailboxes.delete' => fn (ApiRequest $r): ApiResult => $this->show($r, $this->shared->delete($r->actor, $r->param('tenant'), $r->param('shared_mailbox'))),
            'shared_mailboxes.restore' => fn (ApiRequest $r): ApiResult => $this->show($r, $this->shared->restore($r->actor, $r->param('tenant'), $r->param('shared_mailbox'))),
            'shared_mailboxes.permanent_delete_preview' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->shared->previewHardDelete($r->actor, $r->param('tenant'), $r->param('shared_mailbox'))),
            'shared_mailboxes.delete_permanently' => $this->deletePermanently(...),
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $tenant = $r->param('tenant');
        $page = $this->shared->list($r->actor, $tenant, $r->listQuery());
        return new ApiResult(200, [
            'data' => array_map(static fn (SharedMailboxRecord $m): array => $m->toApi($tenant), $page->items),
            'next_cursor' => $page->nextCursor,
        ]);
    }

    private function create(ApiRequest $r): ApiResult
    {
        $shared = $this->shared->create($r->actor, $r->param('tenant'), $r->body)->toApi($r->param('tenant'));
        return new ApiResult(201, $shared, ['ETag' => '"v' . $shared['version'] . '"']);
    }

    private function deletePermanently(ApiRequest $r): ApiResult
    {
        $this->shared->hardDelete($r->actor, $r->param('tenant'), $r->param('shared_mailbox'), $r->confirmToken());
        return new ApiResult(204, null);
    }

    private function show(ApiRequest $r, SharedMailboxRecord $shared): ApiResult
    {
        return ApiResult::resource($shared->toApi($r->param('tenant')));
    }
}
