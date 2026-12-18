<?php

declare(strict_types=1);

namespace Mailkern\Jobs\Tasks;

use Mailkern\Domains\DomainRepository;
use Mailkern\Domains\DomainService;
use Mailkern\Jobs\ScheduledTask;
use Mailkern\Kernel\Logger;

/**
 * Every 10 minutes: check the sending domains that are due, never-checked ones first, a bounded batch per
 * run. Domains still on their way (pending, verifying) are due 10 minutes after their last check, so a
 * tenant who just published their records sees the domain verified soon without pressing anything; settled
 * ones (verified, failing) once an hour, so a removed DKIM record is noticed within the hour. One domain's
 * failure is logged and the batch goes on. HeySender checks identities in its ConnectionRefreshTask; here
 * they have a task of their own.
 */
final class DomainRefreshTask implements ScheduledTask
{
    public const int BATCH = 25;
    public const int SOON_AFTER_SECONDS = 600;
    public const int LATE_AFTER_SECONDS = 3600;

    public function __construct(
        private readonly DomainRepository $domains,
        private readonly DomainService $service,
        private readonly Logger $logger,
    ) {
    }

    public function name(): string
    {
        return 'domains.refresh';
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
                $this->service->refresh($id);
                $checked++;
            } catch (\Throwable $e) {
                $failed++;
                $this->logger->warning('Sending domain check failed', ['domain_id' => $id, 'exception' => $e]);
            }
        }
        return "checked $checked of " . count($ids) . ($failed > 0 ? ", $failed failed" : '');
    }
}
