<?php

declare(strict_types=1);

namespace Mailkern\Jobs\Tasks;

use Mailkern\Jobs\ScheduledTask;
use Mailkern\MailServer\InboundReportService;

/**
 * mail_inbound_reports.prune (M6.5, work item #455): once a day, the DMARC and TLS reports read in more than
 * InboundReportService::KEEP_DAYS days ago are removed, at most PRUNE_BATCH a run.
 */
final class InboundReportPruneTask implements ScheduledTask
{
    public function __construct(private readonly InboundReportService $reports)
    {
    }

    public function name(): string
    {
        return 'mail_inbound_reports.prune';
    }

    public function intervalSeconds(): int
    {
        return 86400;
    }

    public function run(\DateTimeImmutable $now): string
    {
        return 'removed ' . $this->reports->prune($now);
    }
}
