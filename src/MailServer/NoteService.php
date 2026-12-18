<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;

/**
 * A mailbox's notes (#741; docs/MAILSERVER.md section 7, "Notes"): the list (searched and paged) and one note, read
 * from mk-mail with notes:read, the owners' scope (the mail trace's rule for personal content, as contacts:read).
 * They are the notes of the mailbox's Notes folders in Apple's format, the ones the iPhone's Notes app and JMAP's
 * Note type read. A note is given as plain text, never as its HTML. Nothing here changes a note.
 */
final class NoteService
{
    /** mk-mail's note id: "n" and 24 hexadecimal digits (applenote.NoteID, the JMAP Note id). */
    public const string NOTE_ID = '/^n[0-9a-f]{24}$/';
    public const int MAX_PAGE = 200;
    public const int DEFAULT_PAGE = 50;
    public const int MAX_QUERY = 200;
    public const int MAX_TEXT = 65536;

    public function __construct(private readonly MailboxDataAccess $access)
    {
    }

    /**
     * The mailbox's notes, the last changed first: q searches the title and the folder (without regard to case);
     * limit 1 to 200 (default 50); cursor is next_cursor of the page before.
     *
     * @param array<string, mixed> $query
     * @return array{data: list<array<string, mixed>>, total: int, next_cursor: ?string}
     */
    public function notes(Actor $actor, string $tenant, string $mailbox, array $query): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::NOTES_READ);
        $errors = [];
        $q = $query['q'] ?? '';
        if (!is_string($q) || !mb_check_encoding($q, 'UTF-8') || mb_strlen($q) > self::MAX_QUERY) {
            $errors[] = ['pointer' => '/q', 'code' => 'format', 'message' => 'q is a text of at most ' . self::MAX_QUERY . ' characters.'];
            $q = '';
        }
        $limitRaw = $query['limit'] ?? self::DEFAULT_PAGE;
        $limit = is_int($limitRaw) || (is_string($limitRaw) && preg_match('/^\d{1,3}$/', $limitRaw) === 1) ? (int) $limitRaw : 0;
        if ($limit < 1 || $limit > self::MAX_PAGE) {
            $errors[] = ['pointer' => '/limit', 'code' => 'range', 'message' => 'limit is a whole number from 1 to ' . self::MAX_PAGE . '.'];
        }
        $cursor = $query['cursor'] ?? null;
        $offset = 0;
        if ($cursor !== null && $cursor !== '') {
            if (!is_string($cursor) || preg_match('/^o([0-9]{1,6})$/', $cursor, $m) !== 1) {
                $errors[] = ['pointer' => '/cursor', 'code' => 'format', 'message' => 'The cursor is not one this API returned.'];
            } else {
                $offset = (int) $m[1];
            }
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        // mk-mail counts bytes; the limit above counts characters, so a long query in a wide script is cut, not refused
        $answer = $this->access->ask('notes/list', $o['mailbox'], ['query' => mb_strcut(trim($q), 0, self::MAX_QUERY, 'UTF-8'), 'offset' => $offset, 'limit' => $limit]);
        self::expectOk($answer, 'mailbox');
        $data = [];
        foreach (is_array($answer['body']['notes'] ?? null) ? $answer['body']['notes'] : [] as $n) {
            if (is_array($n) && is_string($n['note'] ?? null) && preg_match(self::NOTE_ID, $n['note']) === 1) {
                $data[] = ['object' => 'note_summary'] + self::summary($n, $o['mailbox']['public_id']);
            }
        }
        $next = is_int($answer['body']['next'] ?? null) && $answer['body']['next'] > $offset ? 'o' . $answer['body']['next'] : null;
        return [
            'data' => $data,
            'total' => is_int($answer['body']['total'] ?? null) ? $answer['body']['total'] : count($data),
            'next_cursor' => $next,
        ];
    }

    /** @return array<string, mixed> */
    public function note(Actor $actor, string $tenant, string $mailbox, string $note): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::NOTES_READ);
        if (preg_match(self::NOTE_ID, $note) !== 1) {
            throw Failure::notFound('note');
        }
        $answer = $this->access->ask('notes/get', $o['mailbox'], ['note' => $note]);
        self::expectOk($answer, 'note');
        $n = $answer['body'];
        if (($n['note'] ?? null) !== $note) {
            throw Failure::unavailable('mail_server_error', 'The mail server could not read the mailbox now. Try again later.');
        }
        $attachments = [];
        foreach (is_array($n['attachments'] ?? null) ? array_slice($n['attachments'], 0, 50) : [] as $a) {
            if (is_array($a)) {
                $attachments[] = [
                    'name' => is_string($a['name'] ?? null) && $a['name'] !== '' ? mb_substr($a['name'], 0, 255) : null,
                    'type' => MailboxDataAccess::text($a['type'] ?? null, 100),
                    'size' => is_int($a['size'] ?? null) && $a['size'] >= 0 ? $a['size'] : 0,
                ];
            }
        }
        return ['object' => 'note'] + self::summary($n, $o['mailbox']['public_id']) + [
            'text' => is_string($n['text'] ?? null) ? mb_strcut($n['text'], 0, self::MAX_TEXT, 'UTF-8') : '',
            'truncated' => ($n['truncated'] ?? false) === true,
            'attachments' => $attachments,
        ];
    }

    /**
     * The fields a note and its summary share.
     *
     * @param array<array-key, mixed> $n
     * @return array<string, mixed>
     */
    private static function summary(array $n, string $mailboxId): array
    {
        return [
            'id' => (string) $n['note'],
            'mailbox_id' => $mailboxId,
            'uid' => is_string($n['uid'] ?? null) && $n['uid'] !== '' ? mb_substr($n['uid'], 0, 1024) : null,
            'folder' => MailboxDataAccess::text($n['folder'] ?? null, 1000),
            'title' => MailboxDataAccess::text($n['title'] ?? null, 900),
            'size' => is_int($n['size'] ?? null) && $n['size'] >= 0 ? $n['size'] : 0,
            'created_at' => MailboxDataAccess::stamp($n['created'] ?? null),
            'updated_at' => MailboxDataAccess::stamp($n['modified'] ?? null),
        ];
    }

    /** @param array{status: int, body: array<string, mixed>} $answer */
    private static function expectOk(array $answer, string $what): void
    {
        if ($answer['status'] === 404) {
            throw Failure::notFound($what);
        }
        if ($answer['status'] !== 200) {
            throw Failure::unavailable('mail_server_error', 'The mail server could not read the mailbox now. Try again later.');
        }
    }
}
