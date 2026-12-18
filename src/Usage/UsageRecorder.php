<?php

declare(strict_types=1);

namespace Mailkern\Usage;

use Mailkern\Db\Connection;

/**
 * Counts what a tenant used, per UTC day and metric, in usage_daily. Message metrics are idempotent per
 * subject: recording the same metric for the same message twice counts it once (usage_subjects), so a retry,
 * a reconcile, a redelivered or replayed SES report can never count a message again. Runs inside the caller's
 * transaction, so the count and the change it counts commit together.
 *
 * Each message metric matches the ledger (slices 7 and 8), which Integration\UsageTest checks:
 * - messages_accepted: messages SES accepted, on the day of accepted_at;
 * - messages_delivered, messages_bounced, messages_complained: messages with a delivered, a hard bounce or a
 *   complaint event, once each, on the day SES says it happened (the event's occurred_at). Soft bounces are
 *   temporary and not counted;
 * - api_requests: calls of the API and the MCP tools made with one of the tenant's API keys (not the admin
 *   UI), counted per call without a subject;
 * - smtp_messages: messages submitted over SMTP, which arrives with slice 11; until then it reads zero.
 * - virus_scanned, virus_infected, virus_unscanned (docs/VIRUS-SCANNING.md, slice V5): messages the virus scanner
 *   answered for (clean or infected), those it found a virus in (received or sent), and those it could not answer
 *   for. Counted when the control plane takes in the trace's virus_verdict event (MailTrace), once per message.
 */
final class UsageRecorder
{
    public const string ACCEPTED = 'messages_accepted';
    public const string DELIVERED = 'messages_delivered';
    public const string BOUNCED = 'messages_bounced';
    public const string COMPLAINED = 'messages_complained';
    public const string API_REQUESTS = 'api_requests';
    public const string SMTP_MESSAGES = 'smtp_messages';
    public const string VIRUS_SCANNED = 'virus_scanned';
    public const string VIRUS_INFECTED = 'virus_infected';
    public const string VIRUS_UNSCANNED = 'virus_unscanned';

    /** Every metric, in the order the API and the UI show them. */
    public const array METRICS = [self::ACCEPTED, self::DELIVERED, self::BOUNCED, self::COMPLAINED, self::API_REQUESTS, self::SMTP_MESSAGES, self::VIRUS_SCANNED, self::VIRUS_INFECTED, self::VIRUS_UNSCANNED];

    /** The virus scanner's metrics (V5): the Spam tab's Virus scanning card shows them for the last 7 days. */
    public const array VIRUS_METRICS = [self::VIRUS_SCANNED, self::VIRUS_INFECTED, self::VIRUS_UNSCANNED];

    public const array LABELS = [
        self::ACCEPTED => 'Accepted by SES',
        self::DELIVERED => 'Delivered',
        self::BOUNCED => 'Hard bounces',
        self::COMPLAINED => 'Complaints',
        self::API_REQUESTS => 'API requests',
        self::SMTP_MESSAGES => 'SMTP messages',
        self::VIRUS_SCANNED => 'Scanned for viruses',
        self::VIRUS_INFECTED => 'Viruses found',
        self::VIRUS_UNSCANNED => 'Not scanned for viruses',
    ];

    /** The SES report (Feedback\NormalizedEvent type) that counts for each feedback metric. */
    public const array FROM_FEEDBACK = ['delivered' => self::DELIVERED, 'hard_bounce' => self::BOUNCED, 'complained' => self::COMPLAINED];

    public function __construct(private readonly Connection $db)
    {
    }

    /**
     * Count a subject (a message) once for a metric. True when it counted, false when this subject was counted
     * for this metric before. $at: when it happened (Y-m-d H:i:s…, UTC); now when null.
     */
    public function record(int $tenantId, string $metric, int $quantity, string $subjectType, string $subjectId, ?string $at = null): bool
    {
        self::check($metric, $quantity);
        $now = $this->db->now();
        $day = substr($at ?? $now, 0, 10);
        $inserted = $this->db->execute(
            'INSERT IGNORE INTO usage_subjects (tenant_id, metric, subject_type, subject_id, day, quantity, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)',
            [$tenantId, $metric, $subjectType, $subjectId, $day, $quantity, $now],
        );
        if ($inserted !== 1) {
            return false;
        }
        $this->add($tenantId, $metric, $day, $quantity);
        return true;
    }

    /** Count something that has no subject to dedupe on (an API request), today. */
    public function increment(int $tenantId, string $metric, int $quantity = 1): void
    {
        self::check($metric, $quantity);
        $this->add($tenantId, $metric, substr($this->db->now(), 0, 10), $quantity);
    }

    /** What a tenant used of a metric on a day (Y-m-d). */
    public function count(int $tenantId, string $metric, string $day): int
    {
        return (int) $this->db->value('SELECT count FROM usage_daily WHERE tenant_id = ? AND day = ? AND metric = ?', [$tenantId, $day, $metric]);
    }

    private function add(int $tenantId, string $metric, string $day, int $quantity): void
    {
        $this->db->execute(
            'INSERT INTO usage_daily (tenant_id, day, metric, count) VALUES (?, ?, ?, ?) ON DUPLICATE KEY UPDATE count = count + VALUES(count)',
            [$tenantId, $day, $metric, $quantity],
        );
    }

    private static function check(string $metric, int $quantity): void
    {
        if ($quantity < 1 || !in_array($metric, self::METRICS, true)) {
            throw new \InvalidArgumentException('A usage record needs a known metric and a positive quantity.');
        }
    }
}
