<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\Import\ImportSettingsService;

/** The import_settings.* operations (#1095), nested under their tenant: owners only; the version is the ETag. */
final class ImportSettingsController
{
    public function __construct(private readonly ImportSettingsService $settings)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'import_settings.get' => fn (ApiRequest $r): ApiResult => ApiResult::resource($this->settings->get($r->actor, $r->param('tenant'))->toApi($r->param('tenant'))),
            'import_settings.update' => fn (ApiRequest $r): ApiResult => ApiResult::resource(
                $this->settings->update($r->actor, $r->param('tenant'), $r->ifMatchVersion(), $r->body)->toApi($r->param('tenant')),
            ),
            'import_settings.test_app' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->settings->test($r->actor, $r->param('tenant'), $r->body)->toApi()),
        ];
    }
}
