<?php

declare(strict_types=1);

namespace Mailkern\SesConnections;

/**
 * The state of an SES connection, derived from what the last check found (docs/PLAN.md section 9, slice 4):
 *
 *   pending_credentials → credentials_invalid | feedback_pending | sandbox | ready
 *   feedback_pending → sandbox (the account is still in the SES sandbox) → ready (production access)
 *   any → degraded (AWS switched sending off for the account), paused (a person paused it)
 *
 * The order of the rules is the order of the steps a tenant takes: a key, a key AWS accepts, sending
 * enabled, feedback set up, production access. Each state carries one sentence saying what to do next.
 * Nothing sends before slice 7; from then on only sandbox and ready connections send.
 */
final class ConnectionState
{
    public const string PENDING_CREDENTIALS = 'pending_credentials';
    public const string CREDENTIALS_INVALID = 'credentials_invalid';
    public const string FEEDBACK_PENDING = 'feedback_pending';
    public const string SANDBOX = 'sandbox';
    public const string READY = 'ready';
    public const string DEGRADED = 'degraded';
    public const string PAUSED = 'paused';

    public const array ALL = [self::PENDING_CREDENTIALS, self::CREDENTIALS_INVALID, self::FEEDBACK_PENDING, self::SANDBOX, self::READY, self::DEGRADED, self::PAUSED];

    /** The states in which a connection may send (from slice 7 on). */
    public const array SENDING = [self::SANDBOX, self::READY];

    public const array LABELS = [
        self::PENDING_CREDENTIALS => 'Needs a key',
        self::CREDENTIALS_INVALID => 'Key refused',
        self::FEEDBACK_PENDING => 'Feedback pending',
        self::SANDBOX => 'Sandbox',
        self::READY => 'Ready',
        self::DEGRADED => 'Degraded',
        self::PAUSED => 'Paused',
    ];

    /**
     * @param string|null $keyProblem why AWS refused the key at the last check, or null
     * @param string|null $feedbackProblem why the feedback set-up failed at the last check, or null
     * @return array{state: string, reason: string}
     */
    public static function derive(
        bool $paused,
        bool $hasKey,
        bool $keyVerified,
        ?string $keyProblem,
        ?bool $sendingEnabled,
        bool $feedbackConfigured,
        ?string $feedbackProblem,
        ?bool $sandbox,
        string $region,
        ?string $pausedReason = null,
    ): array {
        if ($paused) {
            // Mailkern's AnomalyGuard pauses with its reason (slice 8); a person pauses without one.
            return self::is(self::PAUSED, $pausedReason !== null && $pausedReason !== ''
                ? $pausedReason . ' Nothing is sent through this connection until someone resumes it: edit it and untick Paused once the list is cleaned.'
                : 'Paused: nothing is sent through this connection until someone resumes it. Checks go on.');
        }
        if (!$hasKey) {
            return self::is(self::PENDING_CREDENTIALS, 'Add an access key from your AWS account to start.');
        }
        if ($keyProblem !== null) {
            return self::is(self::CREDENTIALS_INVALID, $keyProblem);
        }
        if (!$keyVerified) {
            return self::is(self::PENDING_CREDENTIALS, 'The key has not been checked yet. Use "Check now".');
        }
        if ($sendingEnabled === false) {
            return self::is(self::DEGRADED, "AWS has switched sending off for this SES account in $region. Look in the SES console for the reason, then check again.");
        }
        if (!$feedbackConfigured) {
            return self::is(self::FEEDBACK_PENDING, $feedbackProblem ?? 'The key works. Mailkern sets up bounce and complaint feedback (a configuration set and an SNS topic) at the next check.');
        }
        if ($sandbox !== false) {
            return self::is(self::SANDBOX, "The SES account is in the sandbox in $region: it can only send to verified addresses, at most 200 a day. Request production access in the SES console for this region; AWS reviews it within about a day.");
        }
        return self::is(self::READY, 'Ready to send.');
    }

    /** @return array{state: string, reason: string} */
    private static function is(string $state, string $reason): array
    {
        return ['state' => $state, 'reason' => mb_substr($reason, 0, 500)];
    }
}
