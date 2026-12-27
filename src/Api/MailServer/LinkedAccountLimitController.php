<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\Linked\LinkedAccountLimit;

/** platform_linked_accounts.* (work item #2240): the most linked accounts a mailbox may have, for operators only. */
final class LinkedAccountLimitController
{
    public function __construct(private readonly LinkedAccountLimit $limit)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'platform_linked_accounts.get' => fn (ApiRequest $r): ApiResult => ApiResult::resource($this->limit->get($r->actor)),
            'platform_linked_accounts.update' => fn (ApiRequest $r): ApiResult => ApiResult::resource($this->limit->update($r->actor, $r->ifMatchVersion(), $r->body)),
        ];
    }
}
