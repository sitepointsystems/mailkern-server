<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/**
 * What the tenant's SES connections say about sending, read from ses_connections.list. Only a connection in state
 * sandbox or ready, not paused and with sending enabled, can send; every other state stops the check with the
 * connection's own reason.
 */
final class ConnectionVerdict
{
    public const array SENDABLE = ['sandbox', 'ready'];

    /** @param list<string> $lines */
    private function __construct(
        public readonly bool $canSend,
        public readonly array $lines,
        public readonly ?int $remaining24h,
    ) {
    }

    /** @param list<array<string, mixed>> $connections */
    public static function of(array $connections): self
    {
        if ($connections === []) {
            return new self(false, ['The tenant has no SES connection. Connect its Amazon SES account first (tab SES connections).'], null);
        }
        $lines = [];
        $canSend = false;
        $remaining = null;
        foreach ($connections as $c) {
            $state = is_string($c['state'] ?? null) ? $c['state'] : 'unknown';
            $reason = is_string($c['state_reason'] ?? null) ? $c['state_reason'] : '';
            $sendable = in_array($state, self::SENDABLE, true) && ($c['paused'] ?? false) !== true && ($c['sending_enabled'] ?? null) !== false;
            $line = sprintf('%s (%s, %s): %s', (string) ($c['name'] ?? ''), (string) ($c['id'] ?? ''), (string) ($c['region'] ?? ''), $state);
            if ($state === 'sandbox') {
                $line .= ' (the SES sandbox: only verified recipients and the mailbox simulator)';
            }
            if (!$sendable) {
                $line .= ' — cannot send' . ($reason === '' ? '' : ': ' . $reason);
            }
            $quota = is_array($c['quota'] ?? null) ? $c['quota'] : [];
            if ($sendable && is_int($quota['max_24h_send'] ?? null) && is_int($quota['sent_last_24h'] ?? null)) {
                $left = max(0, $quota['max_24h_send'] - $quota['sent_last_24h']);
                $line .= sprintf(', %d of %d sends left in 24 hours', $left, $quota['max_24h_send']);
                $remaining = max($remaining ?? 0, $left);
            }
            $canSend = $canSend || $sendable;
            $lines[] = $line;
        }

        return new self($canSend, $lines, $remaining);
    }
}
