<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\Ai;

use Mailkern\Ai\TenantAiService;
use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Kernel\Clock;

/**
 * The tenant_ai.* operations (#1465, plan #1433 S1), nested under their tenant: owners only; the version is the ETag.
 * Only get is an MCP tool: a key is never sent through one.
 */
final class TenantAiController
{
    public function __construct(private readonly TenantAiService $ai, private readonly Clock $clock)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'tenant_ai.get' => function (ApiRequest $r): ApiResult {
                [$settings, $usage] = $this->ai->get($r->actor, $r->param('tenant'));
                return ApiResult::resource($settings->toApi($r->param('tenant'), $this->clock->now(), $usage));
            },
            'tenant_ai.update' => function (ApiRequest $r): ApiResult {
                [$settings, $usage, $check] = $this->ai->update($r->actor, $r->param('tenant'), $r->ifMatchVersion(), $r->body);
                return ApiResult::resource($settings->toApi($r->param('tenant'), $this->clock->now(), $usage, $check));
            },
            'tenant_ai.key_delete' => function (ApiRequest $r): ApiResult {
                [$settings, $usage] = $this->ai->deleteKey($r->actor, $r->param('tenant'));
                return ApiResult::resource($settings->toApi($r->param('tenant'), $this->clock->now(), $usage));
            },
            'tenant_ai.models' => fn (ApiRequest $r): ApiResult => new ApiResult(200, [
                'object' => 'list',
                'data' => array_map(static fn (array $m): array => ['object' => 'ai_model'] + $m, $this->ai->models($r->actor, $r->param('tenant'))),
            ]),
        ];
    }
}
