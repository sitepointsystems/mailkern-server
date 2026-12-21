<?php

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\DefaultQuotaApply;
use Mailkern\MailServer\MailboxRecord;
use Mailkern\MailServer\MailboxService;
use Mailkern\MailServer\MailboxUsage;

/**
 * The mailboxes.* operations, nested under their tenant. A mailbox never shows its password or its hash. A list and
 * a mailbox carry what it holds (usage, #945), asked of mk-mail in one call per answer; null when not known.
 */
final class MailboxController
{
    public function __construct(
        private readonly MailboxService $mailboxes,
        private readonly ?MailboxUsage $usage = null,
        /** #1550 S6: the tenant's default quota applied to its mailboxes without one. */
        private readonly ?DefaultQuotaApply $defaultQuota = null,
    ) {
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
            'mailboxes.apply_default_quota_preview' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->defaultQuota()->preview($r->actor, $r->param('tenant'))),
            'mailboxes.apply_default_quota' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->defaultQuota()->apply($r->actor, $r->param('tenant'))),
        ];
    }

    private function defaultQuota(): DefaultQuotaApply
    {
        return $this->defaultQuota ?? throw new \LogicException('No DefaultQuotaApply given.');
    }

    private function list(ApiRequest $r): ApiResult
    {
        $tenant = $r->param('tenant');
        $page = $this->mailboxes->list($r->actor, $tenant, $r->listQuery());
        $offered = $this->mailboxes->offeredProtocols();
        $used = $this->used($page->items);
        return new ApiResult(200, [
            'data' => array_map(static fn (MailboxRecord $m): array => $m->toApi($tenant, $offered) + ['usage' => MailboxUsage::toApi($used[$m->id] ?? null, $m->quotaBytes, $m->quotaMessages)], $page->items),
            'next_cursor' => $page->nextCursor,
        ]);
    }

    private function create(ApiRequest $r): ApiResult
    {
        $created = $this->mailboxes->create($r->actor, $r->param('tenant'), $r->body);
        $mailbox = $this->withUsage($created, $r->param('tenant'));
        return new ApiResult(201, $mailbox, ['ETag' => '"v' . $mailbox['version'] . '"']);
    }

    private function deletePermanently(ApiRequest $r): ApiResult
    {
        $this->mailboxes->hardDelete($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->confirmToken());
        return new ApiResult(204, null);
    }

    private function show(ApiRequest $r, MailboxRecord $mailbox): ApiResult
    {
        return ApiResult::resource($this->withUsage($mailbox, $r->param('tenant')));
    }

    /** @return array<string, mixed> */
    private function withUsage(MailboxRecord $mailbox, string $tenant): array
    {
        $used = $this->used([$mailbox]);
        return $mailbox->toApi($tenant, $this->mailboxes->offeredProtocols()) + ['usage' => MailboxUsage::toApi($used[$mailbox->id] ?? null, $mailbox->quotaBytes, $mailbox->quotaMessages)];
    }

    /**
     * What the live mailboxes among $mailboxes hold; a deleted one is not asked for.
     *
     * @param list<MailboxRecord> $mailboxes
     * @return array<int, array{bytes: int, messages: int}>
     */
    private function used(array $mailboxes): array
    {
        $live = array_values(array_filter($mailboxes, static fn (MailboxRecord $m): bool => !$m->isDeleted()));
        if ($this->usage === null || $live === []) {
            return [];
        }
        return $this->usage->of($live[0]->tenantId, array_map(static fn (MailboxRecord $m): int => $m->id, $live));
    }
}
