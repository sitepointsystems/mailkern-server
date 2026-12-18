<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\Kernel\Clock;
use Mailkern\MailServer\DomainIcons\DomainIconService;

/**
 * The domain_icons.* operations (#1425), nested under their tenant: owners only; the version is the ETag. Only get is
 * an MCP tool: the key is never sent through one.
 */
final class DomainIconController
{
    public function __construct(private readonly DomainIconService $icons, private readonly Clock $clock)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'domain_icons.get' => fn (ApiRequest $r): ApiResult => ApiResult::resource($this->icons->get($r->actor, $r->param('tenant'))->toApi($r->param('tenant'), $this->clock->now())),
            'domain_icons.update' => fn (ApiRequest $r): ApiResult => ApiResult::resource(
                $this->icons->update($r->actor, $r->param('tenant'), $r->ifMatchVersion(), $r->body)->toApi($r->param('tenant'), $this->clock->now()),
            ),
            'domain_icons.key_delete' => fn (ApiRequest $r): ApiResult => ApiResult::resource($this->icons->deleteKey($r->actor, $r->param('tenant'))->toApi($r->param('tenant'), $this->clock->now())),
        ];
    }
}
