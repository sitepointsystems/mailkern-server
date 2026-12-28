<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;

/**
 * Whether the mail traces come in on time (work item #2358; platform_mail_trace_status.get), for platform operators
 * only: what mk-mail's /healthz says under trace.shipping (mailserver/internal/traceship).
 *
 * The state and the reason are checked against what mk-mail can send, and its error text is never passed on. A mail
 * server from before #2358 says that it fails, but not since when or why.
 */
final class MailTraceStatusService
{
    /** Why traces are late, as mk-mail names it (traceship.LateAway and the rest). */
    public const array REASONS = ['control_plane_away', 'control_plane_denied', 'control_plane_failing', 'journal'];

    public function __construct(private readonly ?MailServerHealth $health)
    {
    }

    /** @return array{object: string, state: string, since: ?string, reason: ?string, unknown_reason: ?string} */
    public function get(Actor $actor): array
    {
        Access::requireOperator($actor);
        if ($this->health === null) {
            return self::answer('unknown', unknown: 'not_configured');
        }
        try {
            $trace = $this->health->health()['trace'] ?? null;
        } catch (MailServerUnavailable) {
            return self::answer('unknown', unknown: 'not_answering');
        }
        $shipping = is_array($trace) ? ($trace['shipping'] ?? null) : null;
        $state = is_array($shipping) ? ($shipping['state'] ?? null) : null;
        if (!is_array($shipping) || !in_array($state, ['ok', 'failing'], true)) {
            return self::answer('unknown', unknown: 'not_reported');
        }
        if ($state === 'ok') {
            return self::answer('ok');
        }
        $since = is_string($shipping['late_since'] ?? null) && strlen($shipping['late_since']) <= 40 ? MailTrace::time($shipping['late_since']) : null;
        $reason = $shipping['late_reason'] ?? null;
        return self::answer('late', $since?->format('Y-m-d\TH:i:s\Z'), in_array($reason, self::REASONS, true) ? $reason : null);
    }

    /** @return array{object: string, state: string, since: ?string, reason: ?string, unknown_reason: ?string} */
    private static function answer(string $state, ?string $since = null, ?string $reason = null, ?string $unknown = null): array
    {
        return ['object' => 'platform_mail_trace_status', 'state' => $state, 'since' => $since, 'reason' => $reason, 'unknown_reason' => $unknown];
    }
}
