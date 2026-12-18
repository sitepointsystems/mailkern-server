<?php

declare(strict_types=1);

namespace Mailkern\Feedback;

use Mailkern\Db\Connection;
use Mailkern\Messages\MessageRepository;
use Mailkern\Suppressions\SuppressionList;
use Mailkern\Tenancy\Actor;
use Mailkern\Usage\UsageRecorder;
use Mailkern\Webhooks\WebhookEvents;

/**
 * Applies one normalized SES event to slice 7's ledger. Adapted from HeySender (Delivery/Feedback/
 * FeedbackProcessor, commit 8e7b90f) without contacts, opens and clicks:
 *
 *  1. find the message: by the id SES gave it, or by its mk_msg tag (a send that timed out has no SES id
 *     yet), and only among the messages of the connection's tenant sent through that connection;
 *  2. append the event to delivery_events once (its dedupe key, the normalized event's key bound to the
 *     message's id, is unique), so a redelivered or replayed notification changes nothing twice;
 *  3. move the message forward, never back (RANK);
 *  4. suppress the address in the tenant on a hard bounce or a complaint, through Suppressions\SuppressionList
 *     with the source "feedback", in the same transaction, so no later send can slip in between;
 *  5. publish the event to the outbox for the tenant's webhook endpoints (slice 9), in the same transaction
 *     (SES's "Send" report excepted: the dispatcher already published the acceptance);
 *  6. after the commit, ask the AnomalyGuard about the connection.
 *
 * Delays are recorded and counted (the message shows them; the guard's health counts them) but never
 * suppress. A single soft bounce does not suppress either, since the mailbox may accept the next message. An
 * address that keeps soft-bouncing is suppressed by the tenant's rule (SoftBounceRule, #291), also in step 4.
 */
final class FeedbackProcessor
{
    /**
     * Higher rank wins; feedback never moves a message backwards. A message being prepared by a worker right
     * now, a suppressed one and a cancelled one never move: SES has nothing to report on them, and moving a
     * claimed message would race the worker.
     */
    public const array RANK = ['queued' => 0, 'sending' => 1, 'failed' => 1, 'accepted' => 3, 'delayed' => 4, 'soft_bounced' => 5, 'delivered' => 6, 'rejected' => 7, 'hard_bounced' => 7, 'complained' => 8];
    public const array STATE_FOR = ['accepted' => 'accepted', 'delivered' => 'delivered', 'delayed' => 'delayed', 'soft_bounce' => 'soft_bounced', 'hard_bounce' => 'hard_bounced', 'rejected' => 'rejected', 'complained' => 'complained'];
    /** The machine-readable reason a message carries in each feedback state. */
    private const array REASON_FOR = ['delayed' => 'delivery_delay', 'soft_bounced' => 'soft_bounce', 'hard_bounced' => 'hard_bounce', 'rejected' => 'ses_reject', 'complained' => 'complaint'];

    public function __construct(
        private readonly Connection $db,
        private readonly MessageRepository $messages,
        private readonly SuppressionList $suppressions,
        private readonly UsageRecorder $usage,
        private readonly AnomalyGuard $guard,
        private readonly SoftBounceRule $softBounces,
    ) {
    }

    /** @return array{status: string, message_id: ?int} status: processed, duplicate or unmatched */
    public function process(NormalizedEvent $event, int $tenantId, int $connectionId): array
    {
        $id = $this->find($event, $tenantId, $connectionId);
        if ($id === null) {
            return ['status' => 'unmatched', 'message_id' => null];
        }
        $status = $this->db->transaction(function () use ($event, $id, $tenantId): string {
            $current = (string) $this->db->value('SELECT state FROM messages WHERE id = ? FOR UPDATE', [$id]);
            try {
                $this->db->insert('delivery_events', [
                    'tenant_id' => $tenantId,
                    'message_id' => $id,
                    'type' => $event->type,
                    // Unique per message, not across the table: the same record reported for another tenant's
                    // message (another account, another connection) must never count as already applied.
                    'dedupe_key' => hash('sha256', $event->dedupeKey . '|' . $id),
                    'detail' => $event->detail === [] ? null : json_encode($event->detail, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE),
                    'occurred_at' => $this->db->format($event->occurredAt),
                ]);
            } catch (\PDOException $e) {
                if ((string) $e->getCode() === '23000') {
                    return 'duplicate';
                }
                throw $e;
            }
            $this->project($id, $current, $event);
            $metric = UsageRecorder::FROM_FEEDBACK[$event->type] ?? null;
            if ($metric !== null) {
                // Once per message and metric, on the day SES says it happened, whatever the message's state.
                $this->usage->record($tenantId, $metric, 1, 'message', (string) $this->db->value('SELECT public_id FROM messages WHERE id = ?', [$id]), $this->db->format($event->occurredAt));
            }
            if ($event->type === 'hard_bounce' || $event->type === 'complained') {
                $this->suppress($id, $tenantId, $event);
            } elseif ($event->type === 'soft_bounce') {
                // #291: an address that keeps soft-bouncing is suppressed by the tenant's rule.
                $this->softBounces->apply($id, $tenantId, $event->occurredAt);
            }
            $webhook = WebhookEvents::forFeedback($event->type);
            if ($webhook !== null) {
                $this->messages->publish($tenantId, $id, $webhook, $this->db->format($event->occurredAt), $event->detail);
            }
            return 'processed';
        });
        if ($status === 'processed' && in_array($event->type, ['hard_bounce', 'complained'], true)) {
            $this->guard->evaluate($connectionId);
        }
        return ['status' => $status, 'message_id' => $id];
    }

    private function find(NormalizedEvent $event, int $tenantId, int $connectionId): ?int
    {
        $id = null;
        if ($event->providerMessageId !== null && $event->providerMessageId !== '') {
            $id = $this->db->value('SELECT id FROM messages WHERE provider_message_id = ? AND tenant_id = ? AND ses_connection_id = ? ORDER BY id DESC LIMIT 1', [$event->providerMessageId, $tenantId, $connectionId]);
        }
        if (($id === null || $id === false) && $event->messagePublicId !== null && $event->messagePublicId !== '') {
            $id = $this->db->value('SELECT id FROM messages WHERE public_id = ? AND tenant_id = ? AND ses_connection_id = ?', [$event->messagePublicId, $tenantId, $connectionId]);
        }
        return $id === null || $id === false ? null : (int) $id;
    }

    private function project(int $id, string $current, NormalizedEvent $event): void
    {
        $state = self::STATE_FOR[$event->type] ?? null;
        $currentRank = self::RANK[$current] ?? null;
        $row = $this->db->row('SELECT public_id, tenant_id, provider_message_id, accepted_at FROM messages WHERE id = ?', [$id]) ?? [];
        $now = $this->db->now();
        if ($state === null || $currentRank === null || self::RANK[$state] <= $currentRank) {
            // The event is on record; the message keeps its state. A late SES id is still worth keeping.
            if ($currentRank !== null && $row['provider_message_id'] === null && $event->providerMessageId !== null) {
                $this->db->execute('UPDATE messages SET provider_message_id = ? WHERE id = ? AND provider_message_id IS NULL', [$event->providerMessageId, $id]);
            }
            return;
        }
        $at = $this->db->format($event->occurredAt);
        $set = ['state' => $state, 'reason' => self::REASON_FOR[$state] ?? null, 'lease_until' => null, 'lease_owner' => null, 'updated_at' => $now];
        if ($event->providerMessageId !== null && $row['provider_message_id'] === null) {
            $set['provider_message_id'] = $event->providerMessageId;
        }
        if ($row['accepted_at'] === null) {
            $set['accepted_at'] = $at;
        }
        if ($state === 'delivered') {
            $set['delivered_at'] = $at;
        }
        $diagnostic = self::diagnostic($event);
        $set['last_error'] = $diagnostic;
        if ($current === 'sending' || $current === 'queued' || $current === 'failed') {
            // SES had the message after all (a send that timed out, perhaps requeued or failed meanwhile): the
            // uncertain attempts were accepted, and the message counts once, as any accepted message does.
            $this->db->execute("UPDATE delivery_attempts SET state = 'accepted', finished_at = COALESCE(finished_at, ?) WHERE message_id = ? AND state IN ('unknown','in_flight')", [$now, $id]);
            // On the day it counts as accepted: accepted_at, kept or set from this report just above.
            $this->usage->record((int) $row['tenant_id'], UsageRecorder::ACCEPTED, 1, 'message', (string) $row['public_id'], (string) ($row['accepted_at'] ?? $at));
        }
        $this->db->update('messages', $set, ['id' => $id]);
    }

    private function suppress(int $id, int $tenantId, NormalizedEvent $event): void
    {
        $message = $this->messages->byId($id);
        if ($message === null || $message->toEmail === null) {
            return;
        }
        $complaint = $event->type === 'complained';
        $what = $complaint
            ? 'The recipient marked a message as spam'
            : 'SES reported a permanent bounce' . (($event->detail['bounce_subtype'] ?? '') !== '' ? ' (' . $event->detail['bounce_subtype'] . ')' : '');
        $this->suppressions->add($tenantId, $message->toEmail, $complaint ? 'complained' : 'hard_bounced', 'feedback', Actor::system(), mb_substr("$what for {$message->publicId}.", 0, 500));
    }

    /** What SES said, for the message's last_error: the bounce's diagnostic or the reject reason. */
    private static function diagnostic(NormalizedEvent $event): ?string
    {
        $text = match ($event->type) {
            'hard_bounce', 'soft_bounce' => (string) ($event->detail['recipients'][0]['diagnostic'] ?? '') !== ''
                ? (string) $event->detail['recipients'][0]['diagnostic']
                : 'SES reported a ' . ($event->type === 'hard_bounce' ? 'permanent' : 'temporary') . ' bounce (' . (string) ($event->detail['bounce_subtype'] ?? 'unknown') . ').',
            'complained' => 'The recipient marked the message as spam' . (($event->detail['feedback_type'] ?? '') !== '' ? ' (' . $event->detail['feedback_type'] . ')' : '') . '.',
            'rejected' => 'SES rejected the message: ' . (string) ($event->detail['reason'] ?? 'no reason given') . '.',
            'delayed' => 'SES could not deliver yet (' . (string) ($event->detail['delay_type'] ?? 'unknown') . ') and keeps trying.',
            default => '',
        };
        return $text === '' ? null : mb_substr($text, 0, 1000);
    }
}
