<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\Linked\LinkedAccount;
use Mailkern\MailServer\Linked\LinkedAccountService;

/** The linked_accounts.* operations (#1031), nested under their mailbox: owners only (linked_accounts:read, :write). */
final class LinkedAccountController
{
    public function __construct(private readonly LinkedAccountService $accounts)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'linked_accounts.presets' => fn (ApiRequest $r): ApiResult => new ApiResult(200, ['data' => $this->accounts->presets($r->actor, $r->param('tenant')), 'next_cursor' => null]),
            'linked_accounts.list' => $this->list(...),
            'linked_accounts.check' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->accounts->check($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->body)->toApi()),
            'linked_accounts.create' => function (ApiRequest $r): ApiResult {
                $account = $this->accounts->create($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->body)->toApi();
                return new ApiResult(201, $account, ['ETag' => '"v' . $account['version'] . '"']);
            },
            'linked_accounts.get' => fn (ApiRequest $r): ApiResult => $this->show($this->accounts->get($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('linked_account'))),
            'linked_accounts.update' => fn (ApiRequest $r): ApiResult => $this->show($this->accounts->update($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('linked_account'), $r->ifMatchVersion(), $r->body)),
            'linked_accounts.pause' => fn (ApiRequest $r): ApiResult => $this->show($this->accounts->pause($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('linked_account'))),
            'linked_accounts.resume' => fn (ApiRequest $r): ApiResult => $this->show($this->accounts->resume($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('linked_account'))),
            'linked_accounts.check_saved' => fn (ApiRequest $r): ApiResult => $this->show($this->accounts->checkSaved($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('linked_account'))),
            'linked_accounts.delete' => function (ApiRequest $r): ApiResult {
                $this->accounts->delete($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('linked_account'));
                return new ApiResult(204, null);
            },
        ];
    }

    private function list(ApiRequest $r): ApiResult
    {
        $page = $this->accounts->list($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->listQuery());
        return new ApiResult(200, [
            'data' => array_map(static fn (LinkedAccount $a): array => $a->toApi(), $page->items),
            'next_cursor' => $page->nextCursor,
        ]);
    }

    private function show(LinkedAccount $account): ApiResult
    {
        return ApiResult::resource($account->toApi());
    }
}
