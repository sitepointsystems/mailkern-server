<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Ids;
use Mailkern\Kernel\Time;
use Mailkern\Messages\MessageRepository;
use Mailkern\Shared\Outbox\OutboxSubscriber;
use Mailkern\Tenancy\Actor;

/**
 * Delivery reports for mailbox senders (M2.5, docs/MAILSERVER.md section 5, "Bounces and feedback").
 *
 * - As an outbox subscriber it watches what happens to messages. A message a mailbox sent (M2.3) that hard-bounced,
 *   was rejected or failed gets a "failed" report; one still delayed 24 hours after it was sent gets a "delayed"
 *   report. One of each kind per message at most, so an event delivered twice reports once. Messages from API keys
 *   and people get none: they keep their webhooks.
 * - mk-mail asks for the waiting reports (pending, /internal/v1/reports), puts each into the mailbox's Inbox as an
 *   RFC 3464 delivery status notification, and confirms it (done). A report whose mailbox is no longer live or whose
 *   message was erased is closed without an answer.
 *
 * Complaints and soft bounces are not reported: a complaint is the recipient's business, and a soft bounce may be
 * followed by a delivery.
 */
final class MailboxReports implements OutboxSubscriber
{
    public const string PREFIX = 'rpt';
    public const int MAX_LIMIT = 50;
    /** The answer stays under mk-mail's 64 KiB limit for one answer. */
    public const int MAX_ANSWER_BYTES = 56 * 1024;
    public const int MAX_HEADERS_BYTES = 8 * 1024;
    public const string DELAY_AFTER = 'PT24H';

    /** The webhook event type => the report's kind. */
    private const array KINDS = [
        'message.hard_bounced' => 'failed',
        'message.rejected' => 'failed',
        'message.failed' => 'failed',
        'message.delayed' => 'delayed',
    ];

    public function __construct(
        private readonly Connection $db,
        private readonly MessageRepository $messages,
        private readonly MailDirectory $directory,
        private readonly Clock $clock,
    ) {
    }

    public function subscribedTo(): array
    {
        return array_keys(self::KINDS);
    }

    public function handle(array $event): void
    {
        $kind = self::KINDS[$event['event_type']] ?? null;
        if ($kind === null || $event['message_id'] === null) {
            return;
        }
        $row = $this->db->row(
            'SELECT tenant_id, created_by_type, created_by_id, created_at FROM messages WHERE id = ?',
            [$event['message_id']],
        );
        if ($row === null || $row['created_by_type'] !== Actor::MAILBOX || $row['created_by_id'] === null || (int) $row['tenant_id'] !== $event['tenant_id']) {
            return;
        }
        $payload = $event['payload'];
        $occurred = self::time($payload['occurred_at'] ?? null) ?? new \DateTimeImmutable($event['created_at'], new \DateTimeZone('UTC'));
        $detail = is_array($payload['detail'] ?? null) ? $payload['detail'] : [];
        if ($kind === 'delayed') {
            $sent = new \DateTimeImmutable((string) $row['created_at'], new \DateTimeZone('UTC'));
            if ($occurred < $sent->add(new \DateInterval(self::DELAY_AFTER))) {
                return;
            }
        }
        [$status, $diagnostic] = self::explain($event['event_type'], $detail);
        $now = $this->db->now();
        $this->db->execute(
            'INSERT IGNORE INTO mailbox_reports (public_id, tenant_id, mailbox_id, message_id, kind, status, diagnostic, occurred_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)',
            [Ids::make(self::PREFIX, $this->clock->now()), $event['tenant_id'], (int) $row['created_by_id'], $event['message_id'], $kind, $status, $diagnostic, $this->db->format($occurred), $now],
        );
    }

    /**
     * The status code (RFC 3463) and the explanation of an event, from what the ledger holds. A provider's code is
     * used when it is well formed and of the right class; otherwise the general one.
     *
     * @param array<string, mixed> $detail
     * @return array{0: string, 1: ?string}
     */
    public static function explain(string $type, array $detail): array
    {
        $text = static fn (mixed $v): ?string => is_string($v) && trim($v) !== '' ? mb_substr(trim($v), 0, 1000) : null;
        switch ($type) {
            case 'message.hard_bounced':
                $first = is_array($detail['recipients'][0] ?? null) ? $detail['recipients'][0] : [];
                $status = is_string($first['status'] ?? null) && preg_match('/^5\.\d{1,3}\.\d{1,3}$/', $first['status']) === 1 ? $first['status'] : '5.0.0';
                $why = $text($first['diagnostic'] ?? null)
                    ?? $text(trim(((string) ($detail['bounce_type'] ?? '')) . ' ' . ((string) ($detail['bounce_subtype'] ?? ''))));
                return [$status, $why];
            case 'message.rejected':
                return ['5.0.0', $text($detail['diagnostic'] ?? null) ?? $text($detail['reason'] ?? null) ?? 'The sending service refused the message.'];
            case 'message.failed':
                // The worker's own reason may name its internals; the sender gets its code only.
                $code = is_string($detail['reason'] ?? null) && preg_match('/^[a-z_]{1,80}$/', $detail['reason']) === 1 ? $detail['reason'] : 'failed';
                return ['5.0.0', "The message could not be sent ($code)."];
            default:
                return ['4.0.0', $text($detail['delay_type'] ?? null)];
        }
    }

    private static function time(mixed $v): ?\DateTimeImmutable
    {
        if (!is_string($v) || $v === '') {
            return null;
        }
        try {
            return (new \DateTimeImmutable($v))->setTimezone(new \DateTimeZone('UTC'));
        } catch (\Exception) {
            return null;
        }
    }

    /**
     * The waiting reports, oldest first, at most $limit and never more than MAX_ANSWER_BYTES of answer. A report that
     * can no longer be made (its mailbox deleted, its message erased) is closed on the way.
     *
     * @return list<array<string, mixed>>
     */
    public function pending(int $limit): array
    {
        $limit = max(1, min(self::MAX_LIMIT, $limit));
        $out = [];
        $bytes = 0;
        $rows = $this->db->rows(
            'SELECT r.*, m.address AS mailbox_address FROM mailbox_reports r JOIN mailboxes m ON m.id = r.mailbox_id WHERE r.done_at IS NULL ORDER BY r.id LIMIT ' . ($limit * 2),
        );
        foreach ($rows as $r) {
            $mailbox = $this->directory->mailbox((string) $r['mailbox_address']);
            $message = $this->messages->byId((int) $r['message_id']);
            if ($mailbox === null || $mailbox->id !== (int) $r['mailbox_id'] || $message === null || $message->toEmail === null || $message->deletedAt !== null) {
                $this->close((int) $r['id']);
                continue;
            }
            $body = $this->db->row('SELECT message_id_header, purged_at FROM message_bodies WHERE id = ?', [$message->bodyId]) ?? [];
            $report = [
                'id' => (string) $r['public_id'],
                'kind' => (string) $r['kind'],
                'mailbox' => $mailbox->address,
                'recipient' => $message->toEmail,
                'status' => (string) $r['status'],
                'diagnostic' => $r['diagnostic'] === null ? null : (string) $r['diagnostic'],
                'occurred_at' => Time::api((string) $r['occurred_at']),
                'message' => [
                    'id' => $message->publicId,
                    'message_id' => (string) ($body['message_id_header'] ?? ''),
                    'subject' => $message->subject,
                    'sent_at' => Time::api($message->createdAt),
                ],
                'headers' => ($body['purged_at'] ?? null) === null ? $this->headers($message->bodyId) : null,
            ];
            $size = strlen(json_encode($report, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE));
            if ($out !== [] && $bytes + $size > self::MAX_ANSWER_BYTES) {
                break;
            }
            $out[] = $report;
            $bytes += $size;
            if (count($out) >= $limit) {
                break;
            }
        }
        return $out;
    }

    /** The original message's header section, when it is still stored and not longer than MAX_HEADERS_BYTES. */
    private function headers(int $bodyId): ?string
    {
        try {
            $mime = $this->messages->bodyMime($bodyId);
        } catch (\Throwable) {
            return null;
        }
        $end = strpos($mime, "\r\n\r\n");
        if ($end === false || $end + 2 > self::MAX_HEADERS_BYTES || !mb_check_encoding(substr($mime, 0, $end + 2), 'UTF-8')) {
            return null;
        }
        return substr($mime, 0, $end + 2);
    }

    /** Confirms a report was put into the Inbox. False when there is no such report; a second confirmation is true. */
    public function done(string $publicId): bool
    {
        if (!Ids::valid($publicId, self::PREFIX)) {
            return false;
        }
        $id = $this->db->value('SELECT id FROM mailbox_reports WHERE public_id = ?', [$publicId]);
        if ($id === null || $id === false) {
            return false;
        }
        $this->close((int) $id);
        return true;
    }

    private function close(int $id): void
    {
        $this->db->execute('UPDATE mailbox_reports SET done_at = ? WHERE id = ? AND done_at IS NULL', [$this->db->now(), $id]);
    }
}
