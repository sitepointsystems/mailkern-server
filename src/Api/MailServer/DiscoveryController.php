<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\Discovery\DiscoveryService;

/**
 * eDiscovery across a tenant (M8.4, #469): discovery.search (a JSON page, the MCP tool discovery_search) and
 * discovery.export (a ZIP, streamed; no MCP tool), both with discovery:read, the owners' scope.
 */
final class DiscoveryController
{
    public function __construct(private readonly DiscoveryService $discovery)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'discovery.search' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->discovery->search($r->actor, $r->param('tenant'), $r->body)),
            'discovery.export' => fn (ApiRequest $r): ApiResult => $this->discovery->export($r->actor, $r->param('tenant'), $r->body),
        ];
    }
}
