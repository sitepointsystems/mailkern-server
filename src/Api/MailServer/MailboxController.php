<?php

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\MailboxRecord;
use Mailkern\MailServer\MailboxService;

/** The mailboxes.* operations, nested under their tenant. A mailbox never shows its password or its hash. */
final class MailboxController
{
    public function __construct(private readonly MailboxService $mailboxes)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'mailboxes.list' => $this->list(...),
            'mailboxes.create' => $this->create(...),
            'mailboxes.get' => fn (ApiRequest $r): ApiResult => $this->show($r, $this->mailboxes->get($r->actor, $r->param('tenant'), $r->param('mailbox'))),
            'mailboxes.send_usage' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->mailboxes->sendUsage($r->actor, $r->param('tenant'), $r->param('mailbox'))),
            'mailboxes.update' => fn (ApiRequest $r): ApiResult => $this->show($r, $this->mailboxes->update($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->ifMatchVersion(), $r->body)),
            'mailboxes.delete' => fn (ApiRequest $r): ApiResult => $this->show($r, $this->mailboxes->delete($r->actor, $r->param('tenant'), $r->param('mailbox'))),
            'mailboxes.restore' => fn (ApiRequest $r): ApiResult => $this->show($r, $this->mailboxes->restore($r->actor, $r->param('tenant'), $r->param('mailbox'))),
            'mailboxes.permanent_delete_preview' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->mailboxes->previewHardDelete($r->actor, $r->param('tenant'), $r->param('mailbox'))),
            'mailboxes.delete_permanently' => $this->deletePermanently(...),
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $tenant = $r->param('tenant');
        $page = $this->mailboxes->list($r->actor, $tenant, $r->listQuery());
        $offered = $this->mailboxes->offeredProtocols();
        return new ApiResult(200, [
            'data' => array_map(static fn (MailboxRecord $m): array => $m->toApi($tenant, $offered), $page->items),
            'next_cursor' => $page->nextCursor,
        ]);
    }

    private function create(ApiRequest $r): ApiResult
    {
        $mailbox = $this->mailboxes->create($r->actor, $r->param('tenant'), $r->body)->toApi($r->param('tenant'), $this->mailboxes->offeredProtocols());
        return new ApiResult(201, $mailbox, ['ETag' => '"v' . $mailbox['version'] . '"']);
    }

    private function deletePermanently(ApiRequest $r): ApiResult
    {
        $this->mailboxes->hardDelete($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->confirmToken());
        return new ApiResult(204, null);
    }

    private function show(ApiRequest $r, MailboxRecord $mailbox): ApiResult
    {
        return ApiResult::resource($mailbox->toApi($r->param('tenant'), $this->mailboxes->offeredProtocols()));
    }
}
