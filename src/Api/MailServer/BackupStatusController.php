<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\BackupStatusService;

/** platform_backups.get (work item #1724): how the mail server's backups, their off-site copy and restore checks go, for operators only. */
final class BackupStatusController
{
    public function __construct(private readonly BackupStatusService $backups)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return ['platform_backups.get' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->backups->get($r->actor))];
    }
}
