<?php

declare(strict_types=1);

namespace Mailkern\Jobs\Tasks;

use Mailkern\Jobs\ScheduledTask;
use Mailkern\Kernel\Logger;
use Mailkern\MailServer\QuarantineDigestService;

/**
 * mail_quarantine_digests.send (M6.4, work item #454): every hour, the quarantine digests of the last whole UTC days
 * or ISO weeks not decided yet, for the tenants that turned them on (QuarantineDigestService). A period is decided
 * once per mailbox, so the first run after midnight (UTC) delivers it and the others find nothing to do; when the
 * mail server is away, the next run goes on.
 */
final class QuarantineDigestTask implements ScheduledTask
{
    public function __construct(
        private readonly QuarantineDigestService $digests,
        private readonly Logger $logger,
    ) {
    }

    public function name(): string
    {
        return 'mail_quarantine_digests.send';
    }

    public function intervalSeconds(): int
    {
        return 3600;
    }

    public function run(\DateTimeImmutable $now): string
    {
        try {
            $c = $this->digests->run($now);
        } catch (\Throwable $e) {
            $this->logger->warning('Quarantine digests failed', ['exception' => $e]);
            throw $e;
        }
        return "sent {$c['sent']}, skipped {$c['skipped']}" . ($c['waiting'] > 0 ? ', stopped: the mail server is away' : '');
    }
}
