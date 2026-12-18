<?php

declare(strict_types=1);

namespace Mailkern\Messages;

use Mailkern\Delivery\Mime\MimeBuilder;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Fields;
use Mailkern\Shared\Email;

/**
 * What a submission and an update may hold. Pure: no database, no clock beyond the one passed in.
 *
 * - A JSON submission (forSend): from (an address on one of the tenant's verified domains, checked by the
 *   service), an optional from_name, to (1 to 50 addresses), subject, text and/or html, an optional reply_to,
 *   headers (MimeBuilder::ALLOWED_EXTRA_HEADERS and the caller's own List-Unsubscribe), tags and scheduled_at.
 * - A raw submission (forSendMime): from (the envelope sender), to, raw (the final MIME as text) and the
 *   same tags and scheduled_at. The raw message must carry a From header on the same domain as from.
 * - An update (forUpdate): tags and scheduled_at, while the message is queued.
 */
final class MessageRules
{
    public const int MAX_RECIPIENTS = 50;
    public const int MAX_BYTES = 10 * 1024 * 1024;
    public const int MAX_TAGS = 10;
    public const int SCHEDULE_MAX_DAYS = 30;
    public const int IDEMPOTENCY_KEY_MAX = 255;

    /**
     * @param array<string, mixed> $input
     * @return array{from: string, from_name: string, to: list<string>, subject: string, text: string, html: string, reply_to: ?string, headers: array<string, string>, tags: array<string, string>, scheduled_at: ?string}
     */
    public static function forSend(array $input, \DateTimeImmutable $now): array
    {
        $f = (new Fields($input))->only(['from', 'from_name', 'to', 'subject', 'text', 'html', 'reply_to', 'headers', 'tags', 'scheduled_at']);
        self::address($f, $input, 'from', 'From');
        $f->text('from_name', 'From name', 0, 200, false);
        self::recipients($f, $input);
        $f->text('subject', 'Subject', 1, 998, true);
        self::bodyPart($f, $input, 'text', 'Text');
        self::bodyPart($f, $input, 'html', 'HTML');
        if (!$f->has('text') && !$f->has('html')) {
            $f->error('text', 'required', 'Send the message as text, as HTML, or both.');
        }
        if ($f->has('reply_to')) {
            self::address($f, $input, 'reply_to', 'Reply-To');
        }
        self::headers($f, $input);
        self::tags($f, $input);
        self::schedule($f, $now);
        $clean = $f->done();
        $bytes = strlen($clean['text'] ?? '') + strlen($clean['html'] ?? '');
        if ($bytes > self::MAX_BYTES) {
            throw Failure::field('/html', 'too_large', 'The message is larger than 10 MB.');
        }
        /** @var array{from: string, from_name: string, to: list<string>, subject: string, text: string, html: string, reply_to: ?string, headers: array<string, string>, tags: array<string, string>, scheduled_at: ?string} */
        return [
            'from' => $clean['from'],
            'from_name' => $clean['from_name'] ?? '',
            'to' => $clean['to'],
            'subject' => $clean['subject'],
            'text' => $clean['text'] ?? '',
            'html' => $clean['html'] ?? '',
            'reply_to' => $clean['reply_to'] ?? null,
            'headers' => $clean['headers'] ?? [],
            'tags' => $clean['tags'] ?? [],
            'scheduled_at' => $clean['scheduled_at'] ?? null,
        ];
    }

    /**
     * @param array<string, mixed> $input
     * @return array{from: string, to: list<string>, raw: string, from_header: string, subject: string, message_id: ?string, has_date: bool, tags: array<string, string>, scheduled_at: ?string}
     */
    public static function forSendMime(array $input, \DateTimeImmutable $now): array
    {
        $f = (new Fields($input))->only(['from', 'to', 'raw', 'tags', 'scheduled_at']);
        self::address($f, $input, 'from', 'From');
        self::recipients($f, $input);
        $parsed = null;
        if (!$f->has('raw')) {
            $f->error('raw', 'required', 'The raw message is required.');
        } elseif (!is_string($input['raw'])) {
            $f->error('raw', 'type', 'The raw message must be text: the MIME exactly as it is to be sent.');
        } elseif (strlen($input['raw']) > self::MAX_BYTES) {
            $f->error('raw', 'too_large', 'The message is larger than 10 MB.');
        } else {
            $parsed = RawMime::read($input['raw']);
            if ($parsed['error'] !== null) {
                $f->error('raw', $parsed['error']['code'], $parsed['error']['message']);
                $parsed = null;
            } else {
                $f->accept('raw', $parsed['mime']);
            }
        }
        self::tags($f, $input);
        self::schedule($f, $now);
        if ($parsed !== null && $f->valid('from') && Email::domain((string) $parsed['from']) !== Email::domain((string) $f->value('from'))) {
            $f->error('raw', 'from_mismatch', 'The From header of the raw message must be on the same domain as from.');
        }
        $clean = $f->done();
        /** @var array{from: string, to: list<string>, raw: string, from_header: string, subject: string, message_id: ?string, has_date: bool, tags: array<string, string>, scheduled_at: ?string} */
        return [
            'from' => $clean['from'],
            'to' => $clean['to'],
            'raw' => $clean['raw'],
            'from_header' => (string) $parsed['from'],
            'subject' => (string) $parsed['subject'],
            'message_id' => $parsed['message_id'],
            'has_date' => (bool) $parsed['has_date'],
            'tags' => $clean['tags'] ?? [],
            'scheduled_at' => $clean['scheduled_at'] ?? null,
        ];
    }

    /**
     * @param array<string, mixed> $input
     * @return array{tags?: array<string, string>, scheduled_at?: ?string}
     */
    public static function forUpdate(array $input, \DateTimeImmutable $now): array
    {
        $fixedFields = ['from', 'to', 'subject', 'text', 'html', 'raw'];
        $f = (new Fields($input))->only(array_merge(['tags', 'scheduled_at'], $fixedFields));
        foreach ($fixedFields as $fixed) {
            if (array_key_exists($fixed, $input)) {
                $f->error($fixed, 'read_only', 'A message cannot be changed once it is submitted: only its tags and its schedule. Cancel it and send a new one.');
            }
        }
        self::tags($f, $input);
        self::schedule($f, $now);
        /** @var array{tags?: array<string, string>, scheduled_at?: ?string} */
        return $f->done();
    }

    /** The Idempotency-Key header: printable ASCII, at most 255 characters; null when absent. */
    public static function idempotencyKey(?string $header): ?string
    {
        if ($header === null || $header === '') {
            return null;
        }
        if (strlen($header) > self::IDEMPOTENCY_KEY_MAX || preg_match('/^[\x21-\x7E]+$/', $header) !== 1) {
            throw Failure::field('/idempotency_key', 'format', 'The Idempotency-Key header must be 1 to 255 printable ASCII characters without spaces.');
        }
        return $header;
    }

    /** @param array<string, mixed> $input */
    private static function address(Fields $f, array $input, string $name, string $label): void
    {
        if (!$f->has($name)) {
            $f->error($name, 'required', "$label is required.");
            return;
        }
        $email = is_string($input[$name]) ? Email::canonical($input[$name]) : null;
        if ($email === null || strlen($email) > 254) {
            $f->error($name, 'format', "$label must be one e-mail address like name@example.com.");
            return;
        }
        $f->accept($name, $email);
    }

    /** @param array<string, mixed> $input */
    private static function recipients(Fields $f, array $input): void
    {
        if (!$f->has('to')) {
            $f->error('to', 'required', 'To is required: one or more addresses.');
            return;
        }
        $to = is_string($input['to']) ? [$input['to']] : $input['to'];
        if (!is_array($to) || !array_is_list($to) || $to === []) {
            $f->error('to', 'type', 'To must be a list of addresses.');
            return;
        }
        if (count($to) > self::MAX_RECIPIENTS) {
            $f->error('to', 'max_items', 'At most ' . self::MAX_RECIPIENTS . ' recipients per message.');
            return;
        }
        $clean = [];
        foreach ($to as $i => $address) {
            $email = is_string($address) ? Email::canonical($address) : null;
            if ($email === null || strlen($email) > 254) {
                $f->error("to/$i", 'format', 'Recipient ' . ($i + 1) . ' is not a valid e-mail address.');
                return;
            }
            $clean[$email] = true;
        }
        $f->accept('to', array_keys($clean));
    }

    /** @param array<string, mixed> $input */
    private static function bodyPart(Fields $f, array $input, string $name, string $label): void
    {
        if (!$f->has($name)) {
            return;
        }
        if (!is_string($input[$name]) || !mb_check_encoding($input[$name], 'UTF-8')) {
            $f->error($name, 'type', "$label must be UTF-8 text.");
            return;
        }
        if (trim($input[$name]) === '') {
            $f->error($name, 'required', "$label is empty; leave it out instead.");
            return;
        }
        $f->accept($name, $input[$name]);
    }

    /** @param array<string, mixed> $input */
    private static function headers(Fields $f, array $input): void
    {
        if (!$f->has('headers')) {
            return;
        }
        $headers = $input['headers'];
        if (!is_array($headers) || ($headers !== [] && array_is_list($headers))) {
            $f->error('headers', 'type', 'Headers must be an object of header names and values.');
            return;
        }
        $allowed = array_merge(MimeBuilder::ALLOWED_EXTRA_HEADERS, MimeBuilder::CALLER_UNSUBSCRIBE_HEADERS);
        $clean = [];
        foreach ($headers as $name => $value) {
            if (!in_array($name, $allowed, true)) {
                $f->error("headers/$name", 'not_allowed', 'Only these headers can be set: ' . implode(', ', $allowed) . '. Mailkern sets the others.');
                return;
            }
            if (!is_string($value) || $value === '' || strlen($value) > 998 || preg_match('/[\r\n\0]/', $value) === 1) {
                $f->error("headers/$name", 'format', "$name must be one line of text, at most 998 characters.");
                return;
            }
            if ($name === 'List-Unsubscribe' && preg_match('/^<(https:\/\/[^>\s]+|mailto:[^>\s]+)>(,\s*<(https:\/\/[^>\s]+|mailto:[^>\s]+)>)?$/', $value) !== 1) {
                $f->error("headers/$name", 'format', 'List-Unsubscribe must be one or two links in angle brackets, https: or mailto:.');
                return;
            }
            if ($name === 'List-Unsubscribe-Post' && $value !== 'List-Unsubscribe=One-Click') {
                $f->error("headers/$name", 'format', 'List-Unsubscribe-Post can only be "List-Unsubscribe=One-Click".');
                return;
            }
            $clean[(string) $name] = $value;
        }
        $f->accept('headers', $clean);
    }

    /** @param array<string, mixed> $input */
    private static function tags(Fields $f, array $input): void
    {
        if (!$f->has('tags')) {
            return;
        }
        $tags = $input['tags'];
        if (!is_array($tags) || ($tags !== [] && array_is_list($tags))) {
            $f->error('tags', 'type', 'Tags must be an object of names and values.');
            return;
        }
        if (count($tags) > self::MAX_TAGS) {
            $f->error('tags', 'max_items', 'At most ' . self::MAX_TAGS . ' tags.');
            return;
        }
        $clean = [];
        foreach ($tags as $name => $value) {
            $name = (string) $name;
            if (preg_match('/^[A-Za-z0-9_-]{1,64}$/', $name) !== 1 || str_starts_with(strtolower($name), 'mk_')) {
                $f->error("tags/$name", 'format', 'A tag name is 1 to 64 letters, digits, _ or -, and cannot start with mk_ (Mailkern\'s own).');
                return;
            }
            if (!is_string($value) || preg_match('/^[A-Za-z0-9_.@-]{1,255}$/', $value) !== 1) {
                $f->error("tags/$name", 'format', 'A tag value is 1 to 255 letters, digits, _ - . or @ (what SES accepts).');
                return;
            }
            $clean[$name] = $value;
        }
        ksort($clean);
        $f->accept('tags', $clean);
    }

    private static function schedule(Fields $f, \DateTimeImmutable $now): void
    {
        $f->futureTime('scheduled_at', 'Scheduled time', $now);
        $at = $f->valid('scheduled_at') ? $f->value('scheduled_at') : null;
        if (is_string($at) && new \DateTimeImmutable($at, new \DateTimeZone('UTC')) > $now->modify('+' . self::SCHEDULE_MAX_DAYS . ' days')) {
            $f->error('scheduled_at', 'too_late', 'A message can be scheduled at most ' . self::SCHEDULE_MAX_DAYS . ' days ahead.');
        }
    }
}
