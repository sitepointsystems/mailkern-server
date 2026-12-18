<?php

declare(strict_types=1);

namespace Mailkern\Jobs\Tasks;

use Mailkern\Jobs\ScheduledTask;
use Mailkern\Kernel\Logger;
use Mailkern\SesConnections\SesConnectionRepository;
use Mailkern\SesConnections\SesConnectionService;

/**
 * Every 10 minutes: check the SES connections that were not checked in the last hour (quota, sandbox,
 * the key still working, the feedback set-up), oldest check first, a bounded batch per run so one slow
 * AWS account cannot hold up the rest. One connection's failure is logged and the batch goes on. Adapted
 * from HeySender (Delivery/Tasks/ConnectionRefreshTask) without its identity and feedback-loop parts.
 */
final class ConnectionRefreshTask implements ScheduledTask
{
    public const int BATCH = 25;
    public const int DUE_AFTER_SECONDS = 3600;

    public function __construct(
        private readonly SesConnectionRepository $connections,
        private readonly SesConnectionService $service,
        private readonly Logger $logger,
    ) {
    }

    public function name(): string
    {
        return 'ses_connections.refresh';
    }

    public function intervalSeconds(): int
    {
        return 600;
    }

    public function run(\DateTimeImmutable $now): string
    {
        $before = $now->modify('-' . self::DUE_AFTER_SECONDS . ' seconds')->format('Y-m-d H:i:s.v');
        $ids = $this->connections->dueForCheck($before, self::BATCH);
        $checked = 0;
        $failed = 0;
        foreach ($ids as $id) {
            try {
                $this->service->refresh($id);
                $checked++;
            } catch (\Throwable $e) {
                $failed++;
                $this->logger->warning('SES connection check failed', ['connection_id' => $id, 'exception' => $e]);
            }
        }
        return "checked $checked of " . count($ids) . ($failed > 0 ? ", $failed failed" : '');
    }
}
