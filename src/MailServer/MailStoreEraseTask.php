<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Jobs\ScheduledTask;

/**
 * mail_store.erase (#1546, #1571): every minute, up to 20 erasures of an erased mailbox's or tenant's mail that are due
 * go to mk-mail (MailStoreErasures::runDue), each tried again after a failure, from one minute up to one hour apart.
 */
final class MailStoreEraseTask implements ScheduledTask
{
    public function __construct(private readonly MailStoreErasures $erasures)
    {
    }

    public function name(): string
    {
        return 'mail_store.erase';
    }

    public function intervalSeconds(): int
    {
        return MailStoreErasures::RUN_EVERY_SECONDS;
    }

    public function run(\DateTimeImmutable $now): string
    {
        $done = $this->erasures->runDue();
        return "sent {$done['sent']}, erased {$done['erased']}, failed {$done['failed']}";
    }
}
