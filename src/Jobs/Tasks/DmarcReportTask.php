<?php

declare(strict_types=1);

namespace Mailkern\Jobs\Tasks;

use Mailkern\Jobs\ScheduledTask;
use Mailkern\Kernel\Logger;
use Mailkern\MailServer\DmarcReportService;

/**
 * mail_dmarc_reports.send (M5.6, work item #449): every 6 hours, the DMARC aggregate reports of the last whole UTC days
 * that are not decided yet, for the tenants that turned them on (DmarcReportService). A day is decided once per policy
 * domain, so four runs a day send each report once; a domain whose DNS gave no answer is tried at the next run.
 */
final class DmarcReportTask implements ScheduledTask
{
    public function __construct(
        private readonly DmarcReportService $reports,
        private readonly Logger $logger,
    ) {
    }

    public function name(): string
    {
        return 'mail_dmarc_reports.send';
    }

    public function intervalSeconds(): int
    {
        return 6 * 3600;
    }

    public function run(\DateTimeImmutable $now): string
    {
        try {
            $c = $this->reports->run($now);
        } catch (\Throwable $e) {
            $this->logger->warning('DMARC aggregate reports failed', ['exception' => $e]);
            throw $e;
        }
        return "sent {$c['sent']}, skipped {$c['skipped']}, failed {$c['failed']}, waiting for DNS {$c['waiting']}";
    }
}
