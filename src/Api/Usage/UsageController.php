<?php

declare(strict_types=1);

namespace Mailkern\Api\Usage;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Usage\UsageService;

/** Usage (R9), read-only: GET /v1/usage by day and metric. Derived from the ledger, never edited. */
final class UsageController
{
    public function __construct(private readonly UsageService $usage)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return ['usage.list' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->usage->report($r->actor, $r->query))];
    }
}
