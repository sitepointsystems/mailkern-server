<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Jobs\ScheduledTask;

/** mail_storage.check (#1550 S4): every 15 minutes, the tenants' mail storage against their caps (MailStorageCheck). */
final class MailStorageCheckTask implements ScheduledTask
{
    public function __construct(private readonly MailStorageCheck $check)
    {
    }

    public function name(): string
    {
        return 'mail_storage.check';
    }

    public function intervalSeconds(): int
    {
        return 900;
    }

    public function run(\DateTimeImmutable $now): string
    {
        $c = $this->check->run();
        return "checked {$c['checked']}, opened {$c['opened']}, ended {$c['ended']}" . ($c['unknown'] > 0 ? ", not known yet {$c['unknown']}" : '');
    }
}
