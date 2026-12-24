<?php

declare(strict_types=1);

namespace Mailkern\Messages;

use Mailkern\Db\Connection;
use Mailkern\Delivery\Providers\ErrorCategory;
use Mailkern\Delivery\Providers\OutboundEmail;
use Mailkern\Delivery\Providers\SendResult;
use Mailkern\Delivery\Providers\Ses\SesProvider;
use Mailkern\Domains\DomainRepository;
use Mailkern\Domains\DomainState;
use Mailkern\Jobs\JobQueue;
use Mailkern\Jobs\NonRetryableJobException;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Logger;
use Mailkern\SesConnections\ConnectionState;
use Mailkern\SesConnections\SesConnection;
use Mailkern\SesConnections\SesConnectionRepository;
use Mailkern\Shared\RateLimit\RateLimiter;
use Mailkern\Suppressions\SuppressionList;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\SendingPolicy;
use Mailkern\Tenants\TenantRepository;
use Mailkern\Usage\UsageRecorder;

/**
 * Sends one recipient's message through the tenant's SES. The steps and their order are the contract:
 *  1. claim the row with a lease (a second worker claiming the same row gets nothing);
 *  2. hold it while it may not go out (tenant suspended, unless it is an expiry notice (#1779), domain or connection
 *     not usable, quota used up);
 *  3. inside one transaction, recheck suppression and flip to "sending";
 *  4. acquire rate permits for the platform, the tenant and the connection;
 *  5. call SES and record the attempt;
 *  6. accepted, retry with backoff, reject, or on a timeout wait for feedback before retrying.
 *
 * Exactly-once delivery over the internet is not possible. A call that times out may still have been
 * accepted; the message then waits 15 minutes for feedback before one retry with the same Message-ID (the
 * body is stored once), so a duplicate is possible only when SES accepted the first call and its feedback
 * never arrived.
 *
 * Adapted from HeySender (Delivery/Messages/Dispatcher, commit 8e7b90f). Kept: the lease, the race-safe
 * suppression recheck, the three rate buckets, the timeout wait and the reconcile. Dropped: composing,
 * tracking, footers and web versions (the body is final MIME when it is queued), sender profiles, streams
 * and the outbox (webhooks come with slice 9).
 */
final class Dispatcher
{
    public const string JOB = 'message.dispatch';
    public const string LANE = 'delivery';
    public const int LEASE_SECONDS = 120;
    public const int MAX_ATTEMPTS = 8;
    public const int TIMEOUT_WAIT_SECONDS = 900;
    public const int HOLD_SECONDS = 900;
    public const int BACKOFF_BASE_SECONDS = 30;
    public const int BACKOFF_CAP_SECONDS = 3600;
    public const float PLATFORM_RATE = 500.0;
    public const float TENANT_RATE = 100.0;
    /**
     * How much of SES's own ceiling Mailkern uses. Sending at exactly the reported rate leaves nothing for
     * clock skew between workers or a retry landing in the same second, and crossing it costs a throttling
     * error against the tenant's account. At the 14 a second SES grants on leaving the sandbox this sends just
     * under ten.
     */
    public const float RATE_HEADROOM = 0.7;

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly MessageRepository $messages,
        private readonly TenantRepository $tenants,
        private readonly DomainRepository $domains,
        private readonly SesConnectionRepository $connections,
        private readonly SesProvider $ses,
        private readonly SuppressionList $suppressions,
        private readonly RateLimiter $limiter,
        private readonly UsageRecorder $usage,
        private readonly JobQueue $jobs,
        private readonly Logger $logger,
    ) {
    }

    /** Sends per second for one connection, under what SES allows; 1 when SES reported no rate. */
    public static function rateFor(SesConnection $connection): float
    {
        if ($connection->maxSendRate === null || $connection->maxSendRate <= 0) {
            return 1.0;
        }
        return max(1.0, $connection->maxSendRate * self::RATE_HEADROOM);
    }

    /** Exponential backoff for an attempt (1-based), before jitter. */
    public static function backoff(int $attempt): int
    {
        return min(self::BACKOFF_CAP_SECONDS, self::BACKOFF_BASE_SECONDS * (2 ** max(0, $attempt - 1)));
    }

    /** Puts the message's dispatch job on the delivery lane, now or at $at. */
    public function schedule(int $messageId, int $tenantId, ?\DateTimeImmutable $at = null): void
    {
        $options = ['lane' => self::LANE, 'tenant_id' => $tenantId, 'max_attempts' => 3];
        if ($at !== null) {
            $options['available_at'] = $at;
        }
        $this->jobs->enqueue(self::JOB, ['message_id' => $messageId], $options);
    }

    /** @return array<string, mixed> outcome summary for the job result */
    public function dispatch(int $messageId, string $worker): array
    {
        $now = $this->clock->now();
        $claimed = $this->db->execute(
            "UPDATE messages SET state = 'preparing', lease_owner = ?, lease_until = ?, attempts = attempts + 1, updated_at = ? WHERE id = ? AND state = 'queued' AND deleted_at IS NULL AND (scheduled_at IS NULL OR scheduled_at <= ?)",
            [mb_substr($worker, 0, 80), $this->db->format($now->modify('+' . self::LEASE_SECONDS . ' seconds')), $this->db->format($now), $messageId, $this->db->format($now)],
        );
        if ($claimed !== 1) {
            $state = $this->db->value('SELECT state FROM messages WHERE id = ?', [$messageId]);
            if ($state === null) {
                throw new NonRetryableJobException("Message $messageId does not exist.");
            }
            return ['outcome' => 'skipped', 'state' => (string) $state];
        }
        $message = $this->messages->byId($messageId) ?? throw new NonRetryableJobException('Message vanished.');
        try {
            return $this->process($message, $worker);
        } catch (NonRetryableJobException $e) {
            return $this->fail($message, 'internal_error', $e->getMessage());
        } catch (\Throwable $e) {
            // Unexpected: put the message back so the job retry (or the reconcile task) picks it up.
            $this->logger->error('message dispatch failed unexpectedly', ['message_id' => $message->publicId, 'error' => $e->getMessage(), 'exception' => get_class($e)]);
            $this->db->execute(
                "UPDATE messages SET state = 'queued', lease_until = NULL, lease_owner = NULL, attempts = GREATEST(attempts - 1, 0), last_error = ?, updated_at = ? WHERE id = ? AND state IN ('preparing','sending')",
                [mb_substr('internal: ' . $e->getMessage(), 0, 1000), $this->db->now(), $messageId],
            );
            throw $e;
        }
    }

    /** @return array<string, mixed> */
    private function process(Message $message, string $worker): array
    {
        $tenant = $this->tenants->byId($message->tenantId) ?? throw new NonRetryableJobException('Tenant missing.');
        $policy = SendingPolicy::for($tenant, $message->expiryNotice);
        if (!$policy->allowed) {
            return $this->hold($message, 'Held: the tenant may not send (' . $policy->reason . ').');
        }
        $domain = $message->sendingDomainId === null ? null : $this->domains->byId($message->sendingDomainId);
        if ($domain === null) {
            return $this->fail($message, 'domain_missing', 'The sending domain no longer exists.');
        }
        if ($domain->isDeleted()) {
            return $this->hold($message, "Held: the sending domain {$domain->domain} is deleted. Restore it, or cancel the message.");
        }
        $connection = $this->connections->byId($domain->sesConnectionId) ?? throw new NonRetryableJobException('Connection missing.');
        if ($connection->isDeleted()) {
            return $this->hold($message, "Held: the SES connection {$connection->name} is deleted. Restore it, or cancel the message.");
        }
        if (in_array($connection->state, [ConnectionState::PENDING_CREDENTIALS, ConnectionState::CREDENTIALS_INVALID], true)) {
            return $this->fail($message, 'sender_unavailable', "The SES connection {$connection->name} has no working key: {$connection->stateReason}");
        }
        if (!in_array($connection->state, ConnectionState::SENDING, true)) {
            return $this->hold($message, "Held: the SES connection {$connection->name} is " . strtolower(ConnectionState::LABELS[$connection->state] ?? $connection->state) . ". {$connection->stateReason}");
        }
        if ($domain->state !== DomainState::VERIFIED) {
            return $this->hold($message, "Held: the sending domain {$domain->domain} is {$domain->state}. {$domain->stateReason}");
        }
        if ($connection->max24hSend !== null && $connection->max24hSend > 0 && (int) $connection->sentLast24h >= $connection->max24hSend) {
            return $this->hold($message, "Daily sending quota reached: {$connection->sentLast24h} of {$connection->max24hSend} in the last 24 hours.");
        }

        $to = $message->toEmail ?? throw new NonRetryableJobException('The recipient cannot be decrypted.');
        $raw = $this->messages->bodyMime($message->bodyId);

        // Race-safe suppression recheck and daily limit: the flip to "sending" happens in the same transaction.
        // The row of the family's top tenant (the parent, or the tenant itself) is locked first, so two workers
        // cannot both take the last message of the day, for the tenant or for its family.
        $limited = null;
        $blocked = $this->db->transaction(function () use ($message, $connection, &$limited): ?string {
            $tenant = $this->tenants->byId($message->tenantId);
            $parent = $tenant?->parentTenantId === null ? null : $this->tenants->byId($tenant->parentTenantId);
            $limit = $tenant?->dailyMessageLimit();
            $parentLimit = $parent?->dailyMessageLimit();
            $top = $tenant?->parentTenantId ?? $message->tenantId;
            if ($limit !== null || $parentLimit !== null) {
                $this->db->row('SELECT id FROM tenants WHERE id = ? FOR UPDATE', [$top]);
            }
            $this->db->row('SELECT id FROM messages WHERE id = ? FOR UPDATE', [$message->id]);
            $reasons = $this->suppressions->activeReasons($message->tenantId, $message->toEmailHash);
            if ($reasons !== []) {
                sort($reasons);
                $reason = 'suppressed:' . implode(',', $reasons);
                $this->db->update('messages', ['state' => 'suppressed', 'reason' => $reason, 'last_error' => null, 'lease_until' => null, 'lease_owner' => null, 'updated_at' => $this->db->now()], ['id' => $message->id]);
                $this->messages->addEvent($message->tenantId, $message->id, 'suppressed', ['reasons' => $reasons]);
                return $reason;
            }
            if ($tenant !== null && ($limit !== null || $parentLimit !== null)) {
                // Used today: accepted by SES this UTC day, plus handed to SES with the answer not known yet; for
                // the family (the top tenant and its children) when a limit covers it.
                $used = $this->usedToday([$message->tenantId]);
                $family = $tenant->isChild() ? $parentLimit !== null : $limit !== null;
                $familyUsed = $family ? $this->usedToday([$top, ...$this->tenants->liveChildIds($top)]) : null;
                $decision = SendingPolicy::forDispatch($tenant, $used, $parentLimit, $familyUsed, $message->expiryNotice);
                if (!$decision->allowed) {
                    $limited = (string) $decision->text;
                    return null;
                }
            }
            $this->db->update('messages', ['state' => 'sending', 'ses_connection_id' => $connection->id, 'updated_at' => $this->db->now()], ['id' => $message->id]);
            return null;
        });
        if ($limited !== null) {
            return $this->hold($message, $limited);
        }
        if ($blocked !== null) {
            return ['outcome' => 'suppressed', 'reason' => $blocked];
        }

        $now = $this->clock->now();
        foreach ([['send:platform', self::PLATFORM_RATE], ['send:tnt:' . $message->tenantId, self::TENANT_RATE], ['send:conn:' . $connection->id, self::rateFor($connection)]] as [$key, $perSecond]) {
            if ($this->limiter->acquire($key, 1, $perSecond, max(1, (int) floor($perSecond))) < 1) {
                $this->db->execute(
                    "UPDATE messages SET state = 'queued', attempts = GREATEST(attempts - 1, 0), scheduled_at = ?, lease_until = NULL, lease_owner = NULL, updated_at = ? WHERE id = ?",
                    [$this->db->format($now->modify('+1 second')), $this->db->now(), $message->id],
                );
                $this->schedule($message->id, $message->tenantId, $now->modify('+1 second'));
                return ['outcome' => 'rate_limited', 'limit' => $key];
            }
        }

        $attempt = (int) $this->db->value('SELECT attempts FROM messages WHERE id = ?', [$message->id]);
        $this->db->execute(
            "INSERT INTO delivery_attempts (tenant_id, message_id, attempt, worker, state, started_at) VALUES (?, ?, ?, ?, 'in_flight', ?) ON DUPLICATE KEY UPDATE worker = VALUES(worker), state = 'in_flight', started_at = VALUES(started_at), finished_at = NULL",
            [$message->tenantId, $message->id, $attempt, mb_substr($worker, 0, 80), $this->db->now()],
        );
        $result = $this->ses->send($connection, new OutboundEmail($message->publicId, $tenant->publicId, $message->fromEmail, $to, $raw, $message->tags));
        return $this->record($message, $connection, $attempt, $result, $to);
    }

    /** @return array<string, mixed> */
    private function record(Message $message, SesConnection $connection, int $attempt, SendResult $result, string $to): array
    {
        $now = $this->clock->now();
        $attemptState = $result->accepted ? 'accepted' : ($result->errorCategory === ErrorCategory::Timeout ? 'unknown' : ($result->retryable() ? 'failed' : 'rejected'));
        $this->db->execute(
            'UPDATE delivery_attempts SET state = ?, provider_message_id = ?, error_category = ?, diagnostic = ?, request_id = ?, finished_at = ? WHERE message_id = ? AND attempt = ?',
            [$attemptState, $result->providerMessageId, $result->errorCategory?->value, $result->diagnostic === '' ? null : $result->diagnostic, $result->requestId, $this->db->now(), $message->id, $attempt],
        );

        if ($result->accepted) {
            $this->db->transaction(function () use ($message, $result, $connection): void {
                $this->db->execute(
                    "UPDATE messages SET state = 'accepted', provider_message_id = ?, accepted_at = COALESCE(accepted_at, ?), last_error = NULL, lease_until = NULL, lease_owner = NULL, updated_at = ? WHERE id = ? AND state = 'sending'",
                    [$result->providerMessageId, $this->db->now(), $this->db->now(), $message->id],
                );
                $this->db->execute('UPDATE ses_connections SET sent_last_24h = COALESCE(sent_last_24h, 0) + 1 WHERE id = ?', [$connection->id]);
                $this->usage->record($message->tenantId, UsageRecorder::ACCEPTED, 1, 'message', $message->publicId);
                $this->messages->addEvent($message->tenantId, $message->id, 'accepted', ['provider_message_id' => $result->providerMessageId]);
            });
            return ['outcome' => 'accepted', 'provider_message_id' => $result->providerMessageId];
        }

        if ($result->errorCategory === ErrorCategory::Timeout) {
            $this->db->execute(
                "UPDATE messages SET lease_until = ?, lease_owner = NULL, last_error = ?, updated_at = ? WHERE id = ? AND state = 'sending'",
                [$this->db->format($now->modify('+' . self::TIMEOUT_WAIT_SECONDS . ' seconds')), 'SES did not answer in time. Waiting for its feedback before retrying, so the message is not sent twice.', $this->db->now(), $message->id],
            );
            $this->messages->addEvent($message->tenantId, $message->id, 'timeout', ['attempt' => $attempt]);
            return ['outcome' => 'timeout_waiting_feedback'];
        }

        if ($result->retryable() && $attempt < self::MAX_ATTEMPTS) {
            // SES's hint wins on the first retry; after that exponential backoff takes over.
            $backoff = self::backoff($attempt);
            $base = $result->retryAfterSeconds !== null ? max($result->retryAfterSeconds, $attempt > 1 ? $backoff : 0) : $backoff;
            $delay = $base + random_int(0, max(1, intdiv($base, 5)));
            return $this->defer($message, $delay, ucfirst($result->errorCategory->value ?? 'error') . ': ' . $result->diagnostic, countAttempt: true);
        }

        if ($result->errorCategory === ErrorCategory::InvalidRecipient) {
            $this->db->transaction(function () use ($message, $result, $to): void {
                $this->db->update('messages', ['state' => 'rejected', 'reason' => 'invalid_recipient', 'last_error' => mb_substr($result->diagnostic, 0, 1000), 'lease_until' => null, 'lease_owner' => null, 'updated_at' => $this->db->now()], ['id' => $message->id]);
                $this->suppressions->add($message->tenantId, $to, 'invalid', 'feedback', Actor::system(), mb_substr('SES rejected the address when sending ' . $message->publicId . ': ' . $result->diagnostic, 0, 500));
                $this->messages->addEvent($message->tenantId, $message->id, 'rejected', ['category' => 'invalid_recipient', 'diagnostic' => $result->diagnostic]);
            });
            return ['outcome' => 'rejected', 'category' => 'invalid_recipient'];
        }

        if (in_array($result->errorCategory, [ErrorCategory::Auth, ErrorCategory::Config], true)) {
            $this->db->execute('UPDATE ses_connections SET last_error = ? WHERE id = ?', [mb_substr($result->diagnostic, 0, 1000), $connection->id]);
        }
        return $this->fail($message, 'provider_' . ($result->errorCategory->value ?? 'error'), $result->diagnostic !== '' ? $result->diagnostic : 'SES refused the message.');
    }

    /**
     * Messages SES accepted today (UTC) for these tenants, plus those handed to SES whose answer is not known yet.
     *
     * @param list<int> $tenantIds
     */
    private function usedToday(array $tenantIds): int
    {
        $in = implode(', ', array_fill(0, count($tenantIds), '?'));
        return (int) $this->db->value("SELECT COALESCE(SUM(count), 0) FROM usage_daily WHERE day = ? AND metric = ? AND tenant_id IN ($in)", [substr($this->db->now(), 0, 10), UsageRecorder::ACCEPTED, ...$tenantIds])
            + (int) $this->db->value("SELECT COUNT(*) FROM messages WHERE state = 'sending' AND tenant_id IN ($in)", $tenantIds);
    }

    /** Waits without counting an attempt: nothing was tried. Checks again in 15 minutes. @return array<string, mixed> */
    private function hold(Message $message, string $reason): array
    {
        return $this->defer($message, self::HOLD_SECONDS, $reason, countAttempt: false);
    }

    /** @return array<string, mixed> */
    private function defer(Message $message, int $seconds, string $reason, bool $countAttempt): array
    {
        $at = $this->clock->now()->modify("+{$seconds} seconds");
        $reason = mb_substr($reason, 0, 1000);
        $previous = $this->db->value('SELECT last_error FROM messages WHERE id = ?', [$message->id]);
        $this->db->execute(
            "UPDATE messages SET state = 'queued', scheduled_at = ?, lease_until = NULL, lease_owner = NULL, attempts = IF(?, attempts, GREATEST(attempts - 1, 0)), last_error = ?, updated_at = ? WHERE id = ?",
            [$this->db->format($at), $countAttempt ? 1 : 0, $reason, $this->db->now(), $message->id],
        );
        // A hold that repeats every 15 minutes is one event, not one per check.
        if ($countAttempt || $previous !== $reason) {
            $this->messages->addEvent($message->tenantId, $message->id, $countAttempt ? 'deferred' : 'held', ['reason' => $reason, 'until' => $this->db->format($at)]);
        }
        $this->schedule($message->id, $message->tenantId, $at);
        return ['outcome' => 'deferred', 'seconds' => $seconds, 'reason' => $reason];
    }

    /** @return array<string, mixed> */
    private function fail(Message $message, string $code, string $reason): array
    {
        $this->db->update('messages', ['state' => 'failed', 'reason' => mb_substr($code, 0, 80), 'last_error' => mb_substr($reason, 0, 1000), 'lease_until' => null, 'lease_owner' => null, 'updated_at' => $this->db->now()], ['id' => $message->id]);
        $this->messages->addEvent($message->tenantId, $message->id, 'failed', ['reason' => $code, 'detail' => mb_substr($reason, 0, 500)]);
        return ['outcome' => 'failed', 'reason' => $code];
    }

    /**
     * Messages whose lease expired: a claim whose worker died goes back to the queue; a send that timed out
     * and got no feedback within 15 minutes is retried once with the same Message-ID, and fails after a second
     * such timeout.
     *
     * @return array{requeued: int, retried: int, failed: int}
     */
    public function reconcile(): array
    {
        $now = $this->db->now();
        $out = ['requeued' => 0, 'retried' => 0, 'failed' => 0];
        foreach ($this->db->rows("SELECT id, tenant_id, state FROM messages WHERE state IN ('preparing','sending') AND lease_until IS NOT NULL AND lease_until < ? LIMIT 500", [$now]) as $row) {
            $id = (int) $row['id'];
            $tenantId = (int) $row['tenant_id'];
            if ((string) $row['state'] === 'preparing') {
                if ($this->db->execute("UPDATE messages SET state = 'queued', lease_until = NULL, lease_owner = NULL, attempts = GREATEST(attempts - 1, 0), updated_at = ? WHERE id = ? AND state = 'preparing' AND lease_until < ?", [$now, $id, $now]) === 1) {
                    $this->messages->addEvent($tenantId, $id, 'requeued', ['reason' => 'The worker stopped before sending.']);
                    $this->schedule($id, $tenantId);
                    $out['requeued']++;
                }
                continue;
            }
            $uncertain = (int) $this->db->value("SELECT COUNT(*) FROM delivery_attempts WHERE message_id = ? AND state IN ('unknown','in_flight')", [$id]);
            $this->db->execute("UPDATE delivery_attempts SET state = 'unknown', finished_at = COALESCE(finished_at, ?) WHERE message_id = ? AND state = 'in_flight'", [$now, $id]);
            if ($uncertain >= 2) {
                if ($this->db->execute("UPDATE messages SET state = 'failed', reason = 'provider_timeout', last_error = 'SES timed out twice and sent no feedback for either attempt.', lease_until = NULL, lease_owner = NULL, updated_at = ? WHERE id = ? AND state = 'sending'", [$now, $id]) === 1) {
                    $this->messages->addEvent($tenantId, $id, 'failed', ['reason' => 'provider_timeout']);
                    $out['failed']++;
                }
                continue;
            }
            if ($this->db->execute("UPDATE messages SET state = 'queued', scheduled_at = NULL, lease_until = NULL, lease_owner = NULL, last_error = 'Retrying once after a timeout with no feedback from SES.', updated_at = ? WHERE id = ? AND state = 'sending' AND lease_until < ?", [$now, $id, $now]) === 1) {
                $this->messages->addEvent($tenantId, $id, 'requeued', ['reason' => 'No feedback from SES after a timeout: one retry with the same Message-ID.']);
                $this->schedule($id, $tenantId);
                $out['retried']++;
            }
        }
        return $out;
    }
}
