<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\ForwardDomainService;

/** platform_forward_domains.* (work item #1754): the domains a mailbox may forward to, for operators only. */
final class ForwardDomainController
{
    public function __construct(private readonly ForwardDomainService $domains)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'platform_forward_domains.list' => fn (ApiRequest $r): ApiResult => new ApiResult(200, ['data' => $this->domains->list($r->actor), 'next_cursor' => null]),
            'platform_forward_domains.create' => fn (ApiRequest $r): ApiResult => new ApiResult(201, $this->domains->create($r->actor, is_array($r->body) ? $r->body : [])),
            'platform_forward_domains.delete' => function (ApiRequest $r): ApiResult {
                $this->domains->delete($r->actor, $r->param('forward_domain'));
                return new ApiResult(204, null);
            },
        ];
    }
}
