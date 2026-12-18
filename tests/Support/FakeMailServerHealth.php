<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Support;

use Mailkern\MailServer\MailServerHealth;
use Mailkern\MailServer\MailServerUnavailable;

/** mk-mail's /healthz as a test sets it: answer is the decoded body; fail makes it unreachable. */
final class FakeMailServerHealth implements MailServerHealth
{
    /** @var array<string, mixed> */
    public array $answer = ['status' => 'ok', 'version' => 'test', 'listeners' => ['smtp']];
    public bool $fail = false;
    public int $calls = 0;

    public function health(): array
    {
        $this->calls++;
        if ($this->fail) {
            throw new MailServerUnavailable('The fake mail server is down.');
        }
        return $this->answer;
    }

    /** A scanner that answers, with signatures $ageSeconds old, as mk-mail's scan.Monitor reports it. */
    public function scannerOk(int $ageSeconds = 3600, array $warnings = []): void
    {
        $this->answer['virus_scanning'] = [
            'scanner' => 'clamav', 'state' => 'ok', 'engine' => 'ClamAV 1.5.5', 'signatures' => '28196',
            'signatures_date' => '2026-12-07T06:25:42Z', 'signatures_age_seconds' => $ageSeconds,
            'checked_at' => '2026-12-07T10:00:00Z', 'warnings' => $warnings,
        ];
    }
}
