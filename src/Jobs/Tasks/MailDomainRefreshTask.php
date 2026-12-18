<?php

declare(strict_types=1);

namespace Mailkern\Jobs\Tasks;

use Mailkern\Jobs\ScheduledTask;
use Mailkern\Kernel\Logger;
use Mailkern\MailServer\MailDomainRepository;
use Mailkern\MailServer\MailDomainService;

/**
 * mail_domains.refresh (M5.1, work item #444): every 10 minutes, the DNS records of live mail domains are checked
 * without anyone asking, as the sending domains' are (DomainRefreshTask). A domain never checked is checked at the next
 * run; one whose records are not all found, 10 minutes after its last check; a complete one, hourly, so a record that
 * someone removes shows on the page within the hour. At most 25 domains a run, longest unchecked first. The check also
 * removes DKIM keys past their seven days of retirement.
 */
final class MailDomainRefreshTask implements ScheduledTask
{
    public const int BATCH = 25;
    public const int SOON_AFTER_SECONDS = 600;
    public const int LATE_AFTER_SECONDS = 3600;

    public function __construct(
        private readonly MailDomainRepository $domains,
        private readonly MailDomainService $service,
        private readonly Logger $logger,
    ) {
    }

    public function name(): string
    {
        return 'mail_domains.refresh';
    }

    public function intervalSeconds(): int
    {
        return 600;
    }

    public function run(\DateTimeImmutable $now): string
    {
        // A second's slack, so a domain checked exactly one interval ago is due at this run, not the next.
        $soon = $now->modify('-' . (self::SOON_AFTER_SECONDS - 1) . ' seconds')->format('Y-m-d H:i:s.v');
        $late = $now->modify('-' . (self::LATE_AFTER_SECONDS - 1) . ' seconds')->format('Y-m-d H:i:s.v');
        $ids = $this->domains->dueForCheck($soon, $late, self::BATCH);
        $checked = 0;
        $failed = 0;
        foreach ($ids as $id) {
            try {
                if ($this->service->refresh($id) !== null) {
                    $checked++;
                }
            } catch (\Throwable $e) {
                $failed++;
                $this->logger->warning('Mail domain check failed', ['mail_domain_id' => $id, 'exception' => $e]);
            }
        }
        return "checked $checked of " . count($ids) . ($failed > 0 ? ", $failed failed" : '');
    }
}
