<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\MailStoreErasures;

/**
 * mail_store_erasures.late (work item #1571, plan #1546): how many erasures from mk-mail's store have waited over an
 * hour, for operators only (x-mailkern-access: operator). Counts only.
 */
final class MailStoreErasureController
{
    public function __construct(private readonly MailStoreErasures $erasures)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'mail_store_erasures.late' => fn (ApiRequest $r): ApiResult => new ApiResult(200, [
                'object' => 'mail_store_erasures_late',
                'late' => $this->erasures->late(),
                'late_after_seconds' => MailStoreErasures::LATE_AFTER_SECONDS,
            ]),
        ];
    }
}
