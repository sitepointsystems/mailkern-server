<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Jobs\Job;
use Mailkern\Jobs\JobContext;
use Mailkern\Jobs\JobHandler;

/**
 * The quarantine.trim job (#1549): one tenant's quarantine brought back under its cap, queued by the trace ingest
 * when a batch brought that tenant new held copies. What one run leaves (mk-mail away, or more than a batch over) the
 * next batch's job or the hourly retention run takes on, so the job is not retried itself.
 */
final class QuarantineTrimHandler implements JobHandler
{
    public function __construct(private readonly QuarantineService $quarantine)
    {
    }

    public function handle(Job $job, JobContext $ctx): ?array
    {
        $id = $job->payload['tenant_id'] ?? null;
        return ['evicted' => is_int($id) ? $this->quarantine->trimTenant($id) : 0];
    }
}
