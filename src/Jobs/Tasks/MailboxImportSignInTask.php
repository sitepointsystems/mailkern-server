<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Jobs\Tasks;

use Mailkern\Jobs\ScheduledTask;
use Mailkern\MailServer\Import\MailboxImportService;

/**
 * mailbox_imports.sign_in (M8.5, work item #470): every 5 seconds (the device sign-in's polling interval), ask the
 * sources whether the imports waiting for their sign-in were approved. The summary has counts only, never a code,
 * handle or token.
 */
final class MailboxImportSignInTask implements ScheduledTask
{
    public function __construct(private readonly MailboxImportService $imports)
    {
    }

    public function name(): string
    {
        return 'mailbox_imports.sign_in';
    }

    public function intervalSeconds(): int
    {
        return 5;
    }

    public function run(\DateTimeImmutable $now): string
    {
        $counts = $this->imports->checkSignIns();
        return "signed in {$counts['signed_in']}, failed {$counts['failed']}, waiting {$counts['waiting']}";
    }
}
