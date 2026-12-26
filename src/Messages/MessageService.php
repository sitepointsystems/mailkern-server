<?php

declare(strict_types=1);

namespace Mailkern\Messages;

use Mailkern\ApiKeys\ApiKeyRepository;
use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Db\ListQuery;
use Mailkern\Db\Page;
use Mailkern\Deletion\ConfirmTokens;
use Mailkern\Deletion\DeletionPlan;
use Mailkern\Deletion\NotDeleted;
use Mailkern\Delivery\Mime\MimeBuilder;
use Mailkern\Domains\Domain;
use Mailkern\Domains\DomainRepository;
use Mailkern\Domains\DomainState;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Json;
use Mailkern\Kernel\Time;
use Mailkern\Shared\Crypto\LookupHasher;
use Mailkern\Shared\Email;
use Mailkern\Suppressions\SuppressionList;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenancy\SendingPolicy;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;
use Mailkern\Usage\UsageRecorder;

/**
 * The entry point to sending, and a tenant's messages as a resource (docs/PLAN.md section 4, R7).
 *
 * - Send (send, sendMime) stores the final MIME once and one message per recipient, idempotent on the
 *   caller's Idempotency-Key. A suppressed recipient gets a message in state "suppressed" with the reason and
 *   is never queued. Each queued message and its dispatch job commit in one transaction.
 * - Read, list (filters: state, recipient, submission, domain) and the timeline of attempts and events.
 * - Update: tags and the schedule, while the message is queued.
 * - Cancel: a queued message, before it is handed to SES.
 * - Soft delete hides a message (refused while it may still go out: cancel it first); restore shows it.
 * - Hard delete erases it with its attempts and events, and the body when no other recipient uses it.
 */
final class MessageService
{
    /** The kind of submission sendBounce makes: the mail server's expiry notice (#1779). */
    private const string EXPIRY_NOTICE = 'bounce';

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly MessageRepository $messages,
        private readonly TenantRepository $tenants,
        private readonly DomainRepository $domains,
        private readonly ApiKeyRepository $apiKeys,
        private readonly SuppressionList $suppressions,
        private readonly LookupHasher $hasher,
        private readonly MimeBuilder $mime,
        private readonly Dispatcher $dispatcher,
        private readonly AuditLog $audit,
        private readonly ConfirmTokens $tokens,
        private readonly ?UsageRecorder $usage = null,
    ) {
    }

    /**
     * A message built from fields: MimeBuilder makes the MIME.
     *
     * @param array<string, mixed> $input
     * @return array{submission_id: string, created: bool, messages: list<Message>}
     */
    public function send(Actor $actor, string $tenantPublicId, array $input, ?string $idempotencyKey = null): array
    {
        $tenant = $this->sendingTenant($actor, $tenantPublicId);
        $key = MessageRules::idempotencyKey($idempotencyKey);
        $clean = MessageRules::forSend($input, $this->clock->now());
        $domain = $this->sendingDomain($actor, $tenant, $clean['from']);
        $hash = hash('sha256', Json::encode(['json', $clean]));
        if (($existing = $this->replay($tenant, $key, $hash)) !== null) {
            return $existing;
        }
        $submissionId = $this->messages->newSubmissionId();
        $text = $clean['text'] !== '' ? $clean['text'] : self::textOf($clean['html']);
        $html = $clean['html'] !== '' ? $clean['html'] : '<!doctype html><html><body><pre style="font-family:inherit;white-space:pre-wrap">' . htmlspecialchars($clean['text'], ENT_QUOTES) . '</pre></body></html>';
        $raw = $this->mime->build(
            $clean['from'],
            $clean['from_name'],
            $clean['to'],
            $clean['subject'],
            $html,
            $text,
            $submissionId,
            $this->clock->now(),
            $clean['reply_to'],
            extraHeaders: $clean['headers'],
        );
        if (strlen($raw) > MessageRules::MAX_BYTES) {
            throw Failure::field('/html', 'too_large', 'The message is larger than 10 MB once encoded.');
        }
        $messageId = '<' . $submissionId . '@' . Email::domain($clean['from']) . '>';
        return $this->submit($actor, $tenant, $domain, $submissionId, $key, $hash, $raw, $messageId, $clean['from'], $clean['to'], $clean['subject'], $clean['tags'], $clean['scheduled_at'], 'json');
    }

    /**
     * A message whose MIME the caller built (and, from slice 11, SMTP intake). Sent as it is, with a Message-ID
     * and a Date added when it has none, and its Bcc headers removed.
     *
     * @param array<string, mixed> $input
     * @return array{submission_id: string, created: bool, messages: list<Message>}
     */
    public function sendMime(Actor $actor, string $tenantPublicId, array $input, ?string $idempotencyKey = null): array
    {
        return $this->sendRaw($actor, $tenantPublicId, $input, $idempotencyKey, Scope::MESSAGES_WRITE, 'mime');
    }

    /**
     * A message taken over SMTP (slice 11): the envelope and the message as the client sent it, for the API key's
     * own tenant, with the key's smtp:send scope instead of messages:write. The rules are those of sendMime; each
     * message created counts as one of the tenant's SMTP messages, in the same transaction. Since M2.8 the mail server
     * takes these submissions and passes its trace id as the idempotency key, so a call it repeats stores once.
     *
     * @param array<string, mixed> $input from, to, raw
     * @return array{submission_id: string, created: bool, messages: list<Message>}
     */
    public function sendSmtp(Actor $actor, array $input, ?string $idempotencyKey = null): array
    {
        if (!$actor->isApiKey() || $actor->tenantPublicId === null) {
            throw Failure::forbidden('api_key_required', 'Only an API key can do this: SMTP submission signs in with an API key as its password.');
        }
        $envelope = array_intersect_key($input, ['from' => true, 'to' => true, 'raw' => true]);
        return $this->sendRaw($actor, $actor->tenantPublicId, $envelope, $idempotencyKey, Scope::SMTP_SEND, 'smtp');
    }

    /**
     * A message a mailbox submitted to the mail server for recipients on other domains (M2.3, POST
     * /internal/v1/outbound; docs/MAILSERVER.md section 5, "Relay"). The same path as sendSmtp: the tenant's verified
     * sending domain and its own SES connection, suppressions, the ledger and webhooks. The mail server has signed it
     * with DKIM already; nothing here changes a signed header. The idempotency key is the message's trace id, so a
     * call the mail server repeats after a timeout stores the message once.
     *
     * @param array<string, mixed> $input from, to, raw
     * @return array{submission_id: string, created: bool, messages: list<Message>}
     */
    public function sendFromMailbox(Actor $actor, array $input, string $idempotencyKey): array
    {
        if (!$actor->isMailbox() || $actor->tenantPublicId === null) {
            throw Failure::forbidden('mailbox_required', 'Only a mailbox of the mail server can do this.');
        }
        $envelope = array_intersect_key($input, ['from' => true, 'to' => true, 'raw' => true]);
        // #1553: a message that waited in mk-mail's outbound spool carries the time the mailbox submitted it
        $spooledAt = isset($input['spooled_at']) && is_string($input['spooled_at']) ? $input['spooled_at'] : null;
        return $this->sendRaw($actor, $actor->tenantPublicId, $envelope, $idempotencyKey, Scope::SMTP_SEND, 'mailbox', $spooledAt);
    }

    /**
     * A delivery status notification the mail server writes for mail that waited past its deadline in its inbound
     * spool (#1547, decision B1 of its plan): sent through the tenant of the mailbox that stayed full, on its own SES
     * connection, from MAILER-DAEMON at that mailbox's mail domain, idempotent on the bounce's trace id. It is the
     * system's mail, not the mailbox's: the ledger row names the system (so a bounce of it makes no mailbox report), and
     * the mailbox's send limits and pause are not asked. It is the one message a suspended tenant sends (#1779): it is
     * marked as an expiry notice, here and nowhere else, and the dispatcher lets the mark through. A deleted tenant
     * sends none, and the daily limit, the verified domain and the suppressions still apply.
     *
     * @param array<string, mixed> $input from, to, raw
     * @return array{submission_id: string, created: bool, messages: list<Message>}
     */
    public function sendBounce(string $tenantPublicId, array $input, string $idempotencyKey): array
    {
        $envelope = array_intersect_key($input, ['from' => true, 'to' => true, 'raw' => true]);
        return $this->sendRaw(Actor::system(), $tenantPublicId, $envelope, $idempotencyKey, Scope::SMTP_SEND, self::EXPIRY_NOTICE);
    }

    /**
     * @param array<string, mixed> $input
     * @return array{submission_id: string, created: bool, messages: list<Message>}
     */
    private function sendRaw(Actor $actor, string $tenantPublicId, array $input, ?string $idempotencyKey, string $scope, string $kind, ?string $spooledAt = null): array
    {
        $tenant = $this->sendingTenant($actor, $tenantPublicId, $scope, $kind === self::EXPIRY_NOTICE);
        $key = MessageRules::idempotencyKey($idempotencyKey);
        $clean = MessageRules::forSendMime($input, $this->clock->now());
        $domain = $this->sendingDomain($actor, $tenant, $clean['from']);
        $hash = hash('sha256', Json::encode(['mime', $clean['from'], $clean['to'], $clean['tags'], $clean['scheduled_at'], hash('sha256', $clean['raw'])]));
        if (($existing = $this->replay($tenant, $key, $hash)) !== null) {
            return $existing;
        }
        $submissionId = $this->messages->newSubmissionId();
        $raw = $clean['raw'];
        $messageId = $clean['message_id'];
        if ($messageId === null) {
            $messageId = '<' . $submissionId . '@' . Email::domain($clean['from']) . '>';
            $raw = RawMime::withHeader($raw, 'Message-ID', $messageId);
        }
        if (!$clean['has_date']) {
            $raw = RawMime::withHeader($raw, 'Date', $this->clock->now()->format(DATE_RFC2822));
        }
        if (strlen($raw) > MessageRules::MAX_BYTES) {
            throw Failure::field('/raw', 'too_large', 'The message is larger than 10 MB.');
        }
        return $this->submit($actor, $tenant, $domain, $submissionId, $key, $hash, $raw, $messageId, $clean['from'], $clean['to'], $clean['subject'], $clean['tags'], $clean['scheduled_at'], $kind, $spooledAt);
    }

    public function get(Actor $actor, string $tenantPublicId, string $publicId): Message
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MESSAGES_READ);
        return $this->messages->find($publicId, $tenant->id) ?? throw Failure::notFound('message');
    }

    /**
     * Newest first. Filters: state, to (an address, matched exactly by its hash), submission_id and
     * sending_domain_id. The search text matches the subject, the from address, the reason and the ids.
     *
     * @param array{state?: ?string, to?: ?string, to_domain?: ?string, submission_id?: ?string, sending_domain_id?: ?string, trace_id?: ?string} $filters
     * @return Page<Message>
     */
    public function list(Actor $actor, string $tenantPublicId, ListQuery $query, array $filters = []): Page
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MESSAGES_READ);
        $where = [];
        if (($filters['state'] ?? null) !== null) {
            if (!in_array($filters['state'], Message::STATES, true)) {
                throw Failure::field('/message_state', 'enum', 'The message state must be one of: ' . implode(', ', Message::STATES) . '.');
            }
            $where['state'] = $filters['state'];
        }
        if (($filters['to'] ?? null) !== null) {
            $email = Email::canonical((string) $filters['to']) ?? throw Failure::field('/to', 'format', 'To must be one e-mail address.');
            $where['to_email_hash'] = $this->hasher->email($email);
        }
        if (($filters['to_domain'] ?? null) !== null) {
            // #872 S3: the recipient's domain, by its keyed hash (to_domain_hash). A message from before 0055 that the
            // backfill has not reached yet has none, and is not found.
            $domain = self::recipientDomain((string) $filters['to_domain']) ?? throw Failure::field('/to_domain', 'format', 'To domain must be one domain name, such as example.org.');
            $where['to_domain_hash'] = $this->hasher->domain($domain);
        }
        if (($filters['submission_id'] ?? null) !== null) {
            $where['submission_id'] = (string) $filters['submission_id'];
        }
        if (($filters['sending_domain_id'] ?? null) !== null) {
            $where['domain_public_id'] = (string) $filters['sending_domain_id'];
        }
        if (($filters['trace_id'] ?? null) !== null) {
            // The messages a mailbox or an SMTP key handed over through the mail server: its trace id is their key.
            if (preg_match(Message::TRACE_ID, (string) $filters['trace_id']) !== 1) {
                throw Failure::field('/trace_id', 'format', 'A trace id looks like tr_ followed by 26 letters and digits, a dot and a number.');
            }
            $where['body_idempotency_key'] = Message::TRACE_KEY_PREFIX . $filters['trace_id'];
        }
        // An address searches the recipients too (QA report 6): they are stored encrypted, so only an exact match by
        // its keyed hash, never a part of one.
        $search = Email::canonical($query->search);
        if ($search !== null) {
            return $this->messages->list($query, $tenant->id, $where, ['to_email_hash' => $this->hasher->email($search)]);
        }
        // A domain (example.org, or @example.org) searches the recipients' domains the same way (#872 S3): the whole
        // domain, exactly, never a part of one.
        $domain = self::recipientDomain($query->search);
        if ($domain !== null) {
            return $this->messages->list($query, $tenant->id, $where, ['to_domain_hash' => $this->hasher->domain($domain)]);
        }
        return $this->messages->list($query, $tenant->id, $where);
    }

    /**
     * A domain as a recipient's address has it after Email::canonical (ASCII, lower case; an @ in front is allowed),
     * or null when the text is not one domain name with a dot.
     */
    public static function recipientDomain(string $text): ?string
    {
        $text = trim($text);
        if ($text === '' || strlen($text) > 254 || str_contains(substr($text, 1), '@')) {
            return null;
        }
        $canonical = Email::canonical('a@' . ltrim($text, '@'));
        return $canonical === null ? null : Email::domain($canonical);
    }

    /**
     * What happened to the message: each SES call and each event, oldest first. Append-only evidence.
     *
     * @return list<array<string, mixed>>
     */
    public function timeline(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $message = $this->get($actor, $tenantPublicId, $publicId);
        return array_map(static function (array $item): array {
            if (isset($item['detail']['finished_at'])) {
                $item['detail']['finished_at'] = Time::api((string) $item['detail']['finished_at']);
            }
            return ['at' => Time::api($item['at'])] + $item;
        }, $this->messages->timeline($message->id));
    }

    /** @param array<string, mixed> $input */
    public function update(Actor $actor, string $tenantPublicId, string $publicId, ?int $version, array $input): Message
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MESSAGES_WRITE);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag) so a concurrent change is not overwritten.');
        }
        $clean = MessageRules::forUpdate($input, $this->clock->now());
        return $this->db->transaction(function () use ($actor, $tenant, $publicId, $version, $clean): Message {
            $found = $this->messages->find($publicId, $tenant->id) ?? throw Failure::notFound('message');
            $current = $this->messages->lock($found->id) ?? throw Failure::notFound('message');
            if ($current->isDeleted()) {
                throw Failure::conflict('deleted', 'This message is deleted. Restore it before changing it.');
            }
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The message changed since version $version; it is at version {$current->version}. Load it again.");
            }
            if ($current->state !== 'queued') {
                throw Failure::conflict('not_queued', "This message is {$current->state}: only a queued message can be changed.");
            }
            $set = [];
            $detail = [];
            if (array_key_exists('tags', $clean) && $clean['tags'] !== $current->tags) {
                $set['tags'] = $clean['tags'] === [] ? null : Json::encode($clean['tags']);
                $detail['tags_changed'] = true;
            }
            $reschedule = array_key_exists('scheduled_at', $clean) && $clean['scheduled_at'] !== $current->scheduledAt;
            if ($reschedule) {
                $set['scheduled_at'] = $clean['scheduled_at'];
                $detail['scheduled_at'] = ['from' => Time::api($current->scheduledAt), 'to' => Time::api($clean['scheduled_at'])];
            }
            if ($set === []) {
                return $current;
            }
            $this->messages->update($current->id, $version, $set) || throw Failure::preconditionFailed('The message changed while you saved. Load it again.');
            if ($reschedule) {
                // The earlier job finds the new time not reached and skips; this one sends at the new time.
                $this->dispatcher->schedule($current->id, $tenant->id, $clean['scheduled_at'] === null ? null : new \DateTimeImmutable($clean['scheduled_at'], new \DateTimeZone('UTC')));
                $this->messages->addEvent($tenant->id, $current->id, 'rescheduled', ['scheduled_at' => Time::api($clean['scheduled_at'])]);
            }
            $this->audit->record($actor, $tenant->id, 'message.updated', 'message', $current->publicId, $detail);
            return $this->messages->byId($current->id) ?? throw Failure::notFound('message');
        });
    }

    /** Stops a queued message before it is handed to SES. Repeating it on a cancelled message is harmless. */
    public function cancel(Actor $actor, string $tenantPublicId, string $publicId): Message
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MESSAGES_WRITE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): Message {
            $found = $this->messages->find($publicId, $tenant->id) ?? throw Failure::notFound('message');
            $message = $this->messages->lock($found->id) ?? throw Failure::notFound('message');
            if ($message->state === 'cancelled') {
                return $message;
            }
            if ($message->state !== 'queued') {
                throw Failure::conflict('not_cancellable', $message->state === 'preparing' || $message->state === 'sending'
                    ? 'This message is being handed to SES right now and can no longer be cancelled.'
                    : "This message is {$message->state}: only a queued message can be cancelled.");
            }
            $this->db->execute(
                "UPDATE messages SET state = 'cancelled', reason = 'cancelled', last_error = NULL, lease_until = NULL, lease_owner = NULL, version = version + 1, updated_at = ? WHERE id = ? AND state = 'queued'",
                [$this->db->now(), $message->id],
            );
            $this->messages->addEvent($tenant->id, $message->id, 'cancelled', ['by' => $actor->labelIn($tenant->id)]);
            $this->audit->record($actor, $tenant->id, 'message.cancelled', 'message', $message->publicId, []);
            return $this->messages->byId($message->id) ?? throw Failure::notFound('message');
        });
    }

    /** Hides the message. Refused while it may still go out: cancel it first. Repeating it is harmless. */
    public function delete(Actor $actor, string $tenantPublicId, string $publicId): Message
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MESSAGES_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): Message {
            $found = $this->messages->find($publicId, $tenant->id) ?? throw Failure::notFound('message');
            $message = $this->messages->lock($found->id) ?? throw Failure::notFound('message');
            if ($message->isDeleted()) {
                return $message;
            }
            if ($message->inFlight()) {
                throw Failure::conflict('in_flight', "This message is {$message->state} and may still be sent. Cancel it first, then delete it.");
            }
            $this->messages->softDelete($message->id, $actor);
            $this->audit->record($actor, $tenant->id, 'message.deleted', 'message', $message->publicId, ['state' => $message->state]);
            return $this->messages->byId($message->id) ?? throw Failure::notFound('message');
        });
    }

    public function restore(Actor $actor, string $tenantPublicId, string $publicId): Message
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MESSAGES_DELETE);
        return $this->db->transaction(function () use ($actor, $tenant, $publicId): Message {
            $found = $this->messages->find($publicId, $tenant->id) ?? throw Failure::notFound('message');
            $message = $this->messages->lock($found->id) ?? throw Failure::notFound('message');
            if (!$message->isDeleted()) {
                throw Failure::conflict('not_deleted', 'This message is not deleted.');
            }
            if ($tenant->isInactive()) {
                throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore the tenant first.');
            }
            $this->messages->restore($message->id);
            $this->audit->record($actor, $tenant->id, 'message.restored', 'message', $message->publicId, []);
            return $this->messages->byId($message->id) ?? throw Failure::notFound('message');
        });
    }

    /** @return array<string, mixed> */
    public function previewHardDelete(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MESSAGES_DELETE);
        $message = $this->messages->find($publicId, $tenant->id) ?? throw Failure::notFound('message');
        NotDeleted::refuse($message->isDeleted(), 'message');
        $plan = $this->plan($message);
        return $plan->toApi() + $this->tokens->issue($actor, $plan);
    }

    public function hardDelete(Actor $actor, string $tenantPublicId, string $publicId, ?string $token): void
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::MESSAGES_DELETE);
        $this->db->transaction(function () use ($actor, $tenant, $publicId, $token): void {
            $found = $this->messages->find($publicId, $tenant->id) ?? throw Failure::notFound('message');
            $message = $this->messages->lock($found->id) ?? throw Failure::notFound('message');
            NotDeleted::refuse($message->isDeleted(), 'message');
            // Lock the body too, so a second recipient's erase cannot both see the body as shared.
            $this->db->row('SELECT id FROM message_bodies WHERE id = ? FOR UPDATE', [$message->bodyId]);
            $plan = $this->plan($message);
            $this->tokens->consume($token, $actor, $plan);
            $shared = $this->messages->othersOnBody($message->bodyId, $message->id) > 0;
            $this->messages->hardDelete($message->id);
            if (!$shared) {
                $this->messages->deleteBody($message->bodyId);
            }
            // The id and the outcome only: the address and the body go with the rows.
            $this->audit->record($actor, $tenant->id, 'message.erased', 'message', $message->publicId, ['state' => $message->state, 'submission_id' => $message->submissionId, 'body_erased' => !$shared]);
        });
    }

    /**
     * The message's attempts, events and webhook deliveries go with it (cascade); its body too, unless another
     * recipient uses it.
     */
    public function plan(Message $message): DeletionPlan
    {
        $counts = $this->messages->evidenceCounts($message->id);
        $others = $this->messages->othersOnBody($message->bodyId, $message->id);
        $plan = (new DeletionPlan('message', $message->publicId, $message->name()))
            ->cascade('delivery_attempt', $counts['attempts'], 'Each call to SES for this message, with what SES answered.')
            ->cascade('delivery_event', $counts['events'], 'The timeline of this message.')
            ->cascade('webhook_delivery', $counts['webhook_deliveries'], "Webhook deliveries about this message, with the bodies sent (they carry the recipient's address).");
        return $others > 0
            ? $plan->detach('message_body', 1, "The body stays: $others other recipient(s) of submission {$message->submissionId} use it.")
            : $plan->cascade('message_body', 1, 'The message itself (its MIME), for good: no other recipient uses it.');
    }

    /**
     * @param list<string> $recipients
     * @param array<string, string> $tags
     * @return array{submission_id: string, created: bool, messages: list<Message>}
     */
    private function submit(Actor $actor, Tenant $tenant, Domain $domain, string $submissionId, ?string $key, string $hash, string $raw, string $messageId, string $from, array $recipients, string $subject, array $tags, ?string $scheduledAt, string $kind, ?string $spooledAt = null): array
    {
        try {
            return $this->db->transaction(function () use ($actor, $tenant, $domain, $submissionId, $key, $hash, $raw, $messageId, $from, $recipients, $subject, $tags, $scheduledAt, $kind, $spooledAt): array {
                $body = $this->messages->addBody($submissionId, $tenant->id, $key, $hash, $raw, $messageId);
                $created = [];
                $queued = 0;
                foreach ($recipients as $to) {
                    $toHash = $this->hasher->email($to);
                    $reasons = $this->suppressions->activeReasons($tenant->id, $toHash);
                    sort($reasons);
                    $state = $reasons === [] ? 'queued' : 'suppressed';
                    $message = $this->messages->addMessage($tenant->id, $body['id'], $domain->id, $domain->sesConnectionId, $from, $to, $toHash, $this->hasher->domain(Email::domain($to)), $subject, $tags, $state, $reasons === [] ? null : 'suppressed:' . implode(',', $reasons), $scheduledAt, $actor, $kind === self::EXPIRY_NOTICE);
                    if ($state === 'queued') {
                        $queued++;
                        $data = $scheduledAt === null ? [] : ['scheduled_at' => Time::api($scheduledAt)];
                        if ($spooledAt !== null) {
                            $data['spooled_at'] = $spooledAt; // when the mailbox really submitted it (#1553)
                        }
                        $this->messages->addEvent($tenant->id, $message->id, 'queued', $data);
                        $this->dispatcher->schedule($message->id, $tenant->id, $scheduledAt === null ? null : new \DateTimeImmutable($scheduledAt, new \DateTimeZone('UTC')));
                    } else {
                        $this->messages->addEvent($tenant->id, $message->id, 'suppressed', ['reasons' => $reasons]);
                    }
                    $created[] = $message;
                }
                $this->audit->record($actor, $tenant->id, 'messages.submitted', 'submission', $body['public_id'], [
                    'kind' => $kind,
                    'sending_domain_id' => $domain->publicId,
                    'recipients' => count($recipients),
                    'queued' => $queued,
                    'suppressed' => count($recipients) - $queued,
                    'size_bytes' => strlen($raw),
                ] + ($spooledAt === null ? [] : ['spooled_at' => $spooledAt]));
                if ($kind === 'smtp' || $kind === 'mailbox') {
                    // Usage (R9): SMTP messages, one per message created, committed with them; a mailbox's
                    // submission through the mail server is SMTP too.
                    $this->usage?->increment($tenant->id, UsageRecorder::SMTP_MESSAGES, count($created));
                }
                return ['submission_id' => $body['public_id'], 'created' => true, 'messages' => $created];
            });
        } catch (\PDOException $e) {
            // Two requests with the same key at once: the unique key let one through; answer with its submission.
            if ($key !== null && (int) ($e->errorInfo[1] ?? 0) === 1062 && ($existing = $this->replay($tenant, $key, $hash)) !== null) {
                return $existing;
            }
            throw $e;
        }
    }

    /**
     * The earlier submission with this idempotency key, or null when there is none. The same key with a different
     * request is refused: it would silently drop the new one.
     *
     * @return array{submission_id: string, created: bool, messages: list<Message>}|null
     */
    private function replay(Tenant $tenant, ?string $key, string $hash): ?array
    {
        if ($key === null) {
            return null;
        }
        $body = $this->messages->bodyByIdempotencyKey($tenant->id, $key);
        if ($body === null) {
            return null;
        }
        if (!hash_equals($body['request_hash'], $hash)) {
            throw Failure::conflict('idempotency_conflict', "The Idempotency-Key was used for a different request (submission {$body['public_id']}). Use a new key for a new message.");
        }
        return ['submission_id' => $body['public_id'], 'created' => false, 'messages' => $this->messages->ofBody($body['id'])];
    }

    /** The tenant in the path, with messages:write, that may send now; for an expiry notice (#1779) it may be suspended. */
    private function sendingTenant(Actor $actor, string $tenantPublicId, string $scope = Scope::MESSAGES_WRITE, bool $expiryNotice = false): Tenant
    {
        $tenant = $this->tenant($actor, $tenantPublicId, $scope);
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore it before sending.');
        }
        $policy = SendingPolicy::for($tenant, $expiryNotice);
        if (!$policy->allowed) {
            throw Failure::conflict('sending_blocked', 'This tenant may not send right now (' . $policy->reason . ').');
        }
        return $tenant;
    }

    /**
     * The domain of the from address: one of the tenant's live, verified sending domains, and one the API key
     * may send from when its domains are restricted.
     */
    private function sendingDomain(Actor $actor, Tenant $tenant, string $from): Domain
    {
        $name = Email::domain($from);
        $domain = $this->domains->findByName($tenant->id, $name);
        if ($domain === null) {
            throw Failure::field('/from', 'not_found', "$name is not one of this tenant's sending domains. Add it under Domains first.");
        }
        if ($domain->isDeleted()) {
            throw Failure::field('/from', 'domain_deleted', "The sending domain $name is deleted. Restore it before sending from it.");
        }
        if ($domain->state !== DomainState::VERIFIED) {
            throw Failure::field('/from', 'domain_unverified', "The sending domain $name is {$domain->state}, not verified: {$domain->stateReason}");
        }
        if ($actor->isApiKey()) {
            $key = $this->apiKeys->find($actor->publicId, $tenant->id) ?? throw Failure::unauthenticated();
            if ($key->domainRestricted && !in_array($domain->publicId, $key->domainIds, true)) {
                throw Failure::forbidden('domain_not_allowed', "This API key may not send from $name: it is limited to other sending domains.");
            }
        }
        return $domain;
    }

    /** A plain-text part for an HTML-only message, so every message has one. */
    private static function textOf(string $html): string
    {
        $text = (string) preg_replace('#<(script|style)\b[^>]*>.*?</\1>#is', '', $html);
        $text = (string) preg_replace('#<(br|/p|/div|/h[1-6]|/li|/tr)\b[^>]*>#i', "\n", $text);
        $text = html_entity_decode(strip_tags($text), ENT_QUOTES | ENT_HTML5, 'UTF-8');
        return trim((string) preg_replace("/[ \t]+/", ' ', (string) preg_replace("/\n{3,}/", "\n\n", $text)));
    }

    /** The tenant in the path, if the actor reaches it (404 otherwise), and the scope there (403). */
    private function tenant(Actor $actor, string $tenantPublicId, string $scope): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        return $tenant;
    }
}
