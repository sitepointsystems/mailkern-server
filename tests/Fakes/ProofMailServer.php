<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\MailServer\HeldMail;
use Mailkern\MailServer\MailServerHealth;

/**
 * mk-mail as the virus scanning proof (tests/Browser/virus-proof.mjs) needs it, with no mail server running: its
 * health says a clamd scanner answers, with signatures 3 days old (the stale warning), and its quarantine API reads a
 * held message's header, releases it and deletes it. Nothing is stored; each answer is made up.
 */
final class ProofMailServer implements HeldMail, MailServerHealth
{
    public function health(): array
    {
        return ['status' => 'ok', 'version' => 'proof', 'listeners' => ['smtp'], 'virus_scanning' => [
            'scanner' => 'clamav', 'state' => 'ok', 'engine' => 'ClamAV 1.5.5', 'signatures' => '28196',
            'signatures_date' => gmdate('Y-m-d\TH:i:s\Z', time() - 3 * 86400), 'signatures_age_seconds' => 3 * 86400,
            'checked_at' => gmdate('Y-m-d\TH:i:s\Z'), 'warnings' => ['scan_signatures_stale'],
        ]];
    }

    public function post(string $action, array $ids): array
    {
        return match ($action) {
            'headers' => ['status' => 200, 'body' => ['subject' => 'Invoice attached', 'from' => [['name' => null, 'email' => 'billing@sender.example']], 'to' => [['name' => null, 'email' => 'one@virus-proof.example.com']], 'date' => '2026-12-15T09:00:00Z', 'message_id' => 'invoice@sender.example']],
            'release' => ['status' => 200, 'body' => ['folder' => 'f-inbox', 'uid' => 1]],
            'delete' => ['status' => 200, 'body' => ['deleted' => true]],
            default => ['status' => 404, 'body' => ['error' => 'not_found']],
        };
    }
}
