<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\CalendarCopyRuleService;

/**
 * A mailbox's copy rules between two of its calendars (#1144 S2), nested under the mailbox: calendar_copy_rules.list
 * and .get (calendars:read), .create, .update (If-Match) and .delete (calendars:write). Each is an MCP tool.
 */
final class CalendarCopyRuleController
{
    public function __construct(private readonly CalendarCopyRuleService $rules)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'calendar_copy_rules.list' => fn (ApiRequest $r): ApiResult => new ApiResult(200, [
                'data' => $this->rules->list($r->actor, $r->param('tenant'), $r->param('mailbox')),
                'next_cursor' => null,
            ]),
            'calendar_copy_rules.get' => fn (ApiRequest $r): ApiResult => ApiResult::resource($this->rules->get($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('rule'))),
            'calendar_copy_rules.create' => function (ApiRequest $r): ApiResult {
                $rule = $this->rules->create($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->body);
                return new ApiResult(201, $rule, ['ETag' => '"v' . $rule['version'] . '"']);
            },
            'calendar_copy_rules.update' => fn (ApiRequest $r): ApiResult => ApiResult::resource($this->rules->update($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('rule'), $r->ifMatchVersion(), $r->body)),
            'calendar_copy_rules.delete' => function (ApiRequest $r): ApiResult {
                $this->rules->delete($r->actor, $r->param('tenant'), $r->param('mailbox'), $r->param('rule'));
                return new ApiResult(204, null);
            },
        ];
    }
}
