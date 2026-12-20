<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ai;

use Mailkern\Db\Connection;
use Mailkern\Jobs\ScheduledTask;

/**
 * tenant_ai_usage.prune (work item #1465, plan #1433 3.7): once a day, the months of AI assist spend older than KEEP_MONTHS
 * are removed: this month and the twelve before it stay. At most BATCH rows a run.
 */
final class TenantAiUsagePruneTask implements ScheduledTask
{
    public const int KEEP_MONTHS = 13;
    public const int BATCH = 5000;

    public function __construct(private readonly Connection $db)
    {
    }

    public function name(): string
    {
        return 'tenant_ai_usage.prune';
    }

    public function intervalSeconds(): int
    {
        return 86400;
    }

    public function run(\DateTimeImmutable $now): string
    {
        return 'removed ' . $this->db->execute('DELETE FROM tenant_ai_usage WHERE month < ? ORDER BY month, tenant_id LIMIT ' . self::BATCH, [self::firstKeptMonth($now)]);
    }

    /** The oldest month (YYYY-MM) that stays. */
    public static function firstKeptMonth(\DateTimeImmutable $now): string
    {
        return $now->setTimezone(new \DateTimeZone('UTC'))->modify('first day of this month')->modify('-' . (self::KEEP_MONTHS - 1) . ' months')->format('Y-m');
    }
}
