<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\Ai;

use Mailkern\Ai\AssistPrompts;
use Mailkern\Ai\AssistService;
use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;

/**
 * The ai.* operations (#1466, plan #1433 S2): POST /v1/ai/translate, /rewrite, /summarize, /draft-reply and
 * /suggest-subject, for an API key with ai:use, over HTTP and as MCP tools. Each is one call to AssistService, which
 * is the only thing that reaches OpenRouter. The door in the audit line is mcp when the MCP tool catalog made the call
 * (it sets the header mailkern-door), else api.
 */
final class AssistController
{
    public const string DOOR_HEADER = 'mailkern-door';

    public function __construct(private readonly AssistService $assist)
    {
    }

    /** @return array<string, callable(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        $handlers = [];
        foreach (AssistPrompts::OPERATIONS as $operation) {
            $handlers["ai.$operation"] = fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->assist->run(
                $r->actor,
                ($r->headers[self::DOOR_HEADER] ?? '') === 'mcp' ? 'mcp' : 'api',
                $operation,
                $r->body,
            ));
        }
        return $handlers;
    }
}
