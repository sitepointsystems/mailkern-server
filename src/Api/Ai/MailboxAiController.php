<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\Ai;

use Mailkern\Ai\MailboxAiService;
use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;

/**
 * mailbox_ai.get (#1467, plan #1433 S3): GET /v1/tenants/{tenant}/mailboxes/{mailbox}/ai, a mailbox user's own AI
 * assist setting as the tenant's people see it (mailboxes:read), for the mailbox's page. Read only: the switch is the
 * user's choice, changed over JMAP.
 */
final class MailboxAiController
{
    public function __construct(private readonly MailboxAiService $settings)
    {
    }

    /** @return array<string, callable(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'mailbox_ai.get' => fn (ApiRequest $r): ApiResult => new ApiResult(200, $this->settings->get($r->actor, $r->param('tenant'), $r->param('mailbox'))),
        ];
    }
}
