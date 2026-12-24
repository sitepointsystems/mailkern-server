<?php

declare(strict_types=1);

namespace Mailkern\Messages;

use Mailkern\Kernel\Time;

/**
 * One recipient's message: who sends it, to whom (decrypted for display), its subject and tags, and where it
 * stands. The body is shared by every recipient of the submission and lives in message_bodies.
 *
 * States: queued (waiting for the dispatcher, perhaps scheduled), preparing (claimed by a worker),
 * sending (handed to SES, the answer not recorded yet), accepted (SES took it), suppressed (never sent: the
 * address is suppressed), rejected (SES refused the recipient), failed (gave up, with the reason),
 * cancelled (stopped before it was sent). Slice 8 adds what SES reports after acceptance (Feedback\
 * FeedbackProcessor): delayed, soft_bounced, delivered, hard_bounced, complained, and rejected when SES rejects
 * a message it had accepted.
 */
final readonly class Message
{
    public const array STATES = ['queued', 'preparing', 'sending', 'accepted', 'suppressed', 'rejected', 'failed', 'cancelled', 'delivered', 'delayed', 'soft_bounced', 'hard_bounced', 'complained'];
    /**
     * The idempotency key of a message the mail server handed over (a mailbox's or an SMTP key's submission,
     * MailServer\InternalApi): this prefix and the message's trace id, which links the message and its mail trace.
     */
    public const string TRACE_KEY_PREFIX = 'mk-mail:';
    public const string TRACE_ID = '/^tr_[A-Z2-7]{26}\.[1-9][0-9]{0,8}$/';
    /** States in which the message may still go out: soft delete is refused, cancel is not. */
    public const array IN_FLIGHT = ['queued', 'preparing', 'sending'];
    public const array STATE_LABELS = [
        'queued' => 'Queued',
        'preparing' => 'Preparing',
        'sending' => 'Sending',
        'accepted' => 'Accepted',
        'delayed' => 'Delayed',
        'delivered' => 'Delivered',
        'soft_bounced' => 'Soft bounce',
        'hard_bounced' => 'Hard bounce',
        'complained' => 'Complaint',
        'suppressed' => 'Suppressed',
        'rejected' => 'Rejected',
        'failed' => 'Failed',
        'cancelled' => 'Cancelled',
    ];

    /** @param array<string, string> $tags */
    public function __construct(
        public int $id,
        public string $publicId,
        public int $tenantId,
        public int $bodyId,
        public string $submissionId,
        public ?int $sendingDomainId,
        public ?string $sendingDomainPublicId,
        public ?int $sesConnectionId,
        public string $fromEmail,
        public ?string $toEmail,
        public string $toEmailHash,
        public string $subject,
        public array $tags,
        public string $state,
        public ?string $reason,
        public ?string $lastError,
        public int $attempts,
        public ?string $providerMessageId,
        public ?string $scheduledAt,
        public ?string $acceptedAt,
        public int $sizeBytes,
        public int $version,
        public string $createdAt,
        public string $createdByLabel,
        public string $updatedAt,
        public ?string $deletedAt,
        public ?string $deletedByLabel,
        public ?string $deliveredAt = null,
        /** The mail trace of the submission the mail server handed over; null for one made through the API. */
        public ?string $traceId = null,
        /** The mail server's notice that a message expired in its spool (#1779): the one kind a suspended tenant sends. */
        public bool $expiryNotice = false,
    ) {
    }

    /** @param array<string, mixed> $row a messages row joined with its body and domain (MessageRepository) */
    public static function fromRow(array $row, ?string $toEmail): self
    {
        $tags = $row['tags'] === null || $row['tags'] === '' ? [] : json_decode((string) $row['tags'], true);
        return new self(
            (int) $row['id'],
            (string) $row['public_id'],
            (int) $row['tenant_id'],
            (int) $row['body_id'],
            (string) $row['submission_id'],
            $row['sending_domain_id'] === null ? null : (int) $row['sending_domain_id'],
            $row['domain_public_id'] === null ? null : (string) $row['domain_public_id'],
            $row['ses_connection_id'] === null ? null : (int) $row['ses_connection_id'],
            (string) $row['from_email'],
            $toEmail,
            (string) $row['to_email_hash'],
            (string) $row['subject'],
            is_array($tags) ? array_map('strval', $tags) : [],
            (string) $row['state'],
            $row['reason'] === null ? null : (string) $row['reason'],
            $row['last_error'] === null ? null : (string) $row['last_error'],
            (int) $row['attempts'],
            $row['provider_message_id'] === null ? null : (string) $row['provider_message_id'],
            $row['scheduled_at'] === null ? null : (string) $row['scheduled_at'],
            $row['accepted_at'] === null ? null : (string) $row['accepted_at'],
            (int) $row['size_bytes'],
            (int) $row['version'],
            (string) $row['created_at'],
            (string) $row['created_by_label'],
            (string) $row['updated_at'],
            $row['deleted_at'] === null ? null : (string) $row['deleted_at'],
            $row['deleted_by_label'] === null ? null : (string) $row['deleted_by_label'],
            ($row['delivered_at'] ?? null) === null ? null : (string) $row['delivered_at'],
            self::traceOf($row['body_idempotency_key'] ?? null),
            (int) $row['expiry_notice'] === 1,
        );
    }

    private static function traceOf(mixed $key): ?string
    {
        if (!is_string($key) || !str_starts_with($key, self::TRACE_KEY_PREFIX)) {
            return null;
        }
        $trace = substr($key, strlen(self::TRACE_KEY_PREFIX));
        return preg_match(self::TRACE_ID, $trace) === 1 ? $trace : null;
    }

    public function isDeleted(): bool
    {
        return $this->deletedAt !== null;
    }

    public function inFlight(): bool
    {
        return in_array($this->state, self::IN_FLIGHT, true);
    }

    /** The name a person types to confirm a permanent delete: the recipient, or the id when it cannot be read. */
    public function name(): string
    {
        return $this->toEmail ?? $this->publicId;
    }

    /** @return array<string, mixed> */
    public function toApi(string $tenantPublicId): array
    {
        return [
            'id' => $this->publicId,
            'object' => 'message',
            'tenant_id' => $tenantPublicId,
            'submission_id' => $this->submissionId,
            'trace_id' => $this->traceId,
            'sending_domain_id' => $this->sendingDomainPublicId,
            'from' => $this->fromEmail,
            'to' => $this->toEmail,
            'subject' => $this->subject,
            'tags' => (object) $this->tags,
            'state' => $this->state,
            'reason' => $this->reason,
            'last_error' => $this->lastError,
            'attempts' => $this->attempts,
            'provider_message_id' => $this->providerMessageId,
            'size_bytes' => $this->sizeBytes,
            'scheduled_at' => Time::api($this->scheduledAt),
            'accepted_at' => Time::api($this->acceptedAt),
            'delivered_at' => Time::api($this->deliveredAt),
            'version' => $this->version,
            'created_at' => Time::api($this->createdAt),
            'created_by' => $this->createdByLabel,
            'updated_at' => Time::api($this->updatedAt),
            'deleted_at' => Time::api($this->deletedAt),
            'deleted_by' => $this->deletedByLabel,
        ];
    }
}
