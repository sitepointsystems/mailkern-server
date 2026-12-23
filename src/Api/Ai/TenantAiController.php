<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\Ai;

use Mailkern\Ai\PlatformAiSettings;
use Mailkern\Ai\TenantAiService;
use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Kernel\Clock;

/**
 * The tenant_ai.* operations (#1465, plan #1433 S1), nested under their tenant: owners only; the version is the ETag.
 * Only get is an MCP tool: a key is never sent through one. The platform_ai.* operations (#1884) are the platform
 * operator's setting, operators only, under the same rules.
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
                return ApiResult::resource($settings->toApi($r->param('tenant'), $this->clock->now(), $usage, $this->ai->platform()));
            },
            'tenant_ai.update' => function (ApiRequest $r): ApiResult {
                [$settings, $usage, $check] = $this->ai->update($r->actor, $r->param('tenant'), $r->ifMatchVersion(), $r->body);
                return ApiResult::resource($settings->toApi($r->param('tenant'), $this->clock->now(), $usage, $this->ai->platform(), $check));
            },
            'tenant_ai.key_delete' => function (ApiRequest $r): ApiResult {
                [$settings, $usage] = $this->ai->deleteKey($r->actor, $r->param('tenant'));
                return ApiResult::resource($settings->toApi($r->param('tenant'), $this->clock->now(), $usage, $this->ai->platform()));
            },
            'tenant_ai.models' => fn (ApiRequest $r): ApiResult => self::models($this->ai->models($r->actor, $r->param('tenant'))),
            'platform_ai.get' => fn (ApiRequest $r): ApiResult => $this->platform($r, $this->ai->operatorGet($r->actor)),
            'platform_ai.update' => fn (ApiRequest $r): ApiResult => $this->platform($r, $this->ai->operatorUpdate($r->actor, $r->ifMatchVersion(), $r->body)),
            'platform_ai.key_delete' => fn (ApiRequest $r): ApiResult => $this->platform($r, $this->ai->operatorDeleteKey($r->actor)),
            'platform_ai.models' => fn (ApiRequest $r): ApiResult => self::models($this->ai->operatorModels($r->actor)),
        ];
    }

    private function platform(ApiRequest $r, PlatformAiSettings $settings): ApiResult
    {
        return ApiResult::resource($settings->toOperatorApi($this->clock->now(), $this->ai->operatorSplit($r->actor)));
    }

    /** @param list<array<string, mixed>> $models */
    private static function models(array $models): ApiResult
    {
        return new ApiResult(200, ['object' => 'list', 'data' => array_map(static fn (array $m): array => ['object' => 'ai_model'] + $m, $models)]);
    }
}
