<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Jobs\ScheduledTask;

/**
 * mail_changes.prune (work item #1548, decision C3): every hour, the change feed's rows older than
 * MailChanges::KEEP_HOURS are removed, the newest always kept. A day is far longer than any feed outage mk-mail rides
 * out; one that lasted longer gets `reset` and drops every cached answer.
 */
final class MailChangesPruneTask implements ScheduledTask
{
    public function __construct(private readonly MailChanges $changes)
    {
    }

    public function name(): string
    {
        return 'mail_changes.prune';
    }

    public function intervalSeconds(): int
    {
        return 3600;
    }

    public function run(\DateTimeImmutable $now): string
    {
        return 'removed ' . $this->changes->prune($now);
    }
}
