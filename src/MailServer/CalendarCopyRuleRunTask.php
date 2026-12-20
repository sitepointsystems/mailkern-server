<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Jobs\ScheduledTask;

/**
 * calendar_copy_rules.run (#1144 S2): every 5 minutes, mk-mail runs each active copy rule of a live mailbox, so a copy
 * follows its original within minutes. A rule also runs right after it is made or changed (CalendarCopyRuleService).
 */
final class CalendarCopyRuleRunTask implements ScheduledTask
{
    public function __construct(private readonly CalendarCopyRuleService $rules)
    {
    }

    public function name(): string
    {
        return 'calendar_copy_rules.run';
    }

    public function intervalSeconds(): int
    {
        return CalendarCopyRuleService::RUN_EVERY_SECONDS;
    }

    public function run(\DateTimeImmutable $now): string
    {
        $done = $this->rules->runDue();
        return "run {$done['run']}, failed {$done['failed']}";
    }
}
