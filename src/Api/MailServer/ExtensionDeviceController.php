<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\ExtensionDeviceService;

/** A mailbox's devices of one of the mail server's extensions (#1491), nested under the mailbox: extension_devices.list and .delete. */
final class ExtensionDeviceController
{
    public function __construct(private readonly ExtensionDeviceService $devices)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'extension_devices.list' => fn (ApiRequest $r): ApiResult => new ApiResult(200, [
                'data' => $this->devices->list($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('extension')),
                'next_cursor' => null,
            ]),
            'extension_devices.delete' => function (ApiRequest $r): ApiResult {
                $this->devices->remove($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('extension'), $r->param('device'));
                return new ApiResult(204, null);
            },
        ];
    }
}
