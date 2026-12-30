<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;

/**
 * A mailbox's contacts (M7.7, #462; docs/MAILSERVER.md section 7): its address books, their contacts (searched and
 * paged) and one contact, read from mk-mail with contacts:read, the owners' scope (the mail trace's rule for personal
 * content). Nothing here changes a contact: they are the mailbox's, kept by its contacts program over CardDAV.
 */
final class ContactService
{
    public const string BOOK_ID = CalendarService::CALENDAR_ID;
    public const string CONTACT_ID = CalendarService::EVENT_ID;
    public const int MAX_PAGE = 200;
    public const int DEFAULT_PAGE = 50;
    public const int MAX_QUERY = 200;
    /** The images a photo is given as; mk-mail tells the type from the bytes. */
    public const array PHOTO_TYPES = ['image/jpeg', 'image/png', 'image/webp', 'image/gif'];

    public function __construct(private readonly MailboxDataAccess $access)
    {
    }

    /** @return list<array<string, mixed>> */
    public function addressBooks(Actor $actor, string $tenant, string $mailbox): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::CONTACTS_READ);
        $answer = $this->access->ask('contacts/books', $o['mailbox']);
        self::expectOk($answer, 'mailbox');
        $out = [];
        foreach (is_array($answer['body']['address_books'] ?? null) ? $answer['body']['address_books'] : [] as $b) {
            if (is_array($b) && is_string($b['id'] ?? null) && preg_match(self::BOOK_ID, $b['id']) === 1) {
                $out[] = [
                    'object' => 'address_book',
                    'id' => $b['id'],
                    'mailbox_id' => $o['mailbox']['public_id'],
                    'name' => MailboxDataAccess::text($b['name'] ?? null, 128),
                    'display_name' => MailboxDataAccess::text($b['display_name'] ?? null),
                    'description' => MailboxDataAccess::text($b['description'] ?? null),
                    'contacts' => is_int($b['contacts'] ?? null) ? $b['contacts'] : 0,
                    'created_at' => MailboxDataAccess::stamp($b['created'] ?? null),
                ];
            }
        }
        return $out;
    }

    /**
     * The address book's contacts in order of name: q searches the name, organization, e-mail addresses and telephone
     * numbers (without regard to case); limit 1 to 200 (default 50); cursor is next_cursor of the page before.
     *
     * @param array<string, mixed> $query
     * @return array{data: list<array<string, mixed>>, total: int, next_cursor: ?string, truncated: bool}
     */
    public function contacts(Actor $actor, string $tenant, string $mailbox, string $book, array $query): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::CONTACTS_READ);
        $errors = [];
        $q = $query['q'] ?? '';
        if (!is_string($q) || mb_strlen($q) > self::MAX_QUERY || !mb_check_encoding($q, 'UTF-8')) {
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
        if (preg_match(self::BOOK_ID, $book) !== 1) {
            throw Failure::notFound('address book');
        }
        // mk-mail counts bytes; the limit above counts characters, so a long query in a wide script is cut, not refused
        $answer = $this->access->ask('contacts/list', $o['mailbox'], ['address_book' => $book, 'query' => mb_strcut(trim($q), 0, self::MAX_QUERY, 'UTF-8'), 'offset' => $offset, 'limit' => $limit]);
        self::expectOk($answer, 'address book');
        $data = [];
        foreach (is_array($answer['body']['contacts'] ?? null) ? $answer['body']['contacts'] : [] as $c) {
            if (is_array($c) && is_string($c['contact'] ?? null) && preg_match(self::CONTACT_ID, $c['contact']) === 1) {
                $data[] = [
                    'object' => 'contact_summary',
                    'id' => $c['contact'],
                    'address_book_id' => $book,
                    'mailbox_id' => $o['mailbox']['public_id'],
                    'uid' => MailboxDataAccess::text($c['uid'] ?? null),
                    'name' => MailboxDataAccess::text($c['name'] ?? null),
                    'organization' => MailboxDataAccess::text($c['organization'] ?? null),
                    'emails' => MailboxDataAccess::strings($c['emails'] ?? null, 3, 254),
                    'phones' => MailboxDataAccess::strings($c['phones'] ?? null, 3, 100),
                    'kind' => self::kind($c['kind'] ?? null),
                    'photo_version' => self::photoVersion($c['photo_version'] ?? null),
                    'updated_at' => MailboxDataAccess::stamp($c['modified'] ?? null),
                ];
            }
        }
        $next = is_int($answer['body']['next'] ?? null) && $answer['body']['next'] > $offset ? 'o' . $answer['body']['next'] : null;
        return [
            'data' => $data,
            'total' => is_int($answer['body']['total'] ?? null) ? $answer['body']['total'] : count($data),
            'next_cursor' => $next,
            'truncated' => ($answer['body']['truncated'] ?? false) === true,
        ];
    }

    /** @return array<string, mixed> */
    public function contact(Actor $actor, string $tenant, string $mailbox, string $book, string $contact): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::CONTACTS_READ);
        if (preg_match(self::BOOK_ID, $book) !== 1) {
            throw Failure::notFound('address book');
        }
        if (preg_match(self::CONTACT_ID, $contact) !== 1) {
            throw Failure::notFound('contact');
        }
        $answer = $this->access->ask('contacts/get', $o['mailbox'], ['address_book' => $book, 'contact' => $contact]);
        self::expectOk($answer, 'contact');
        $c = $answer['body'];
        $values = static function (mixed $list, int $max): array {
            $out = [];
            foreach (is_array($list) ? array_slice($list, 0, 20) : [] as $v) {
                if (is_array($v) && is_string($v['value'] ?? null)) {
                    $out[] = ['value' => mb_substr($v['value'], 0, $max), 'types' => MailboxDataAccess::strings($v['types'] ?? null, 5, 40)];
                }
            }
            return $out;
        };
        $text = static fn (string $k, int $max = 500): ?string => is_string($c[$k] ?? null) && $c[$k] !== '' ? mb_substr($c[$k], 0, $max) : null;
        return [
            'object' => 'contact',
            'id' => $contact,
            'address_book_id' => $book,
            'mailbox_id' => $o['mailbox']['public_id'],
            'uid' => (string) $text('uid'),
            'version' => is_string($c['etag'] ?? null) && preg_match('/^[0-9a-f]{1,64}$/', $c['etag']) === 1 ? $c['etag'] : null,
            'vcard_version' => in_array($c['version'] ?? null, ['3.0', '4.0'], true) ? $c['version'] : null,
            'kind' => self::kind($c['kind'] ?? null),
            'name' => (string) $text('name'),
            'family_name' => $text('family_name'),
            'given_name' => $text('given_name'),
            'nickname' => $text('nickname'),
            'organization' => $text('organization'),
            'title' => $text('title'),
            'birthday' => $text('birthday', 40),
            'note' => $text('note', 8000),
            'emails' => $values($c['emails'] ?? null, 254),
            'phones' => $values($c['phones'] ?? null, 100),
            'addresses' => $values($c['addresses'] ?? null, 500),
            'urls' => $values($c['urls'] ?? null, 500),
            'categories' => MailboxDataAccess::strings($c['categories'] ?? null, 20, 100),
            'has_photo' => self::photoVersion($c['photo_version'] ?? null) !== null,
            'photo_version' => self::photoVersion($c['photo_version'] ?? null),
            'updated_at' => MailboxDataAccess::stamp($c['modified'] ?? null),
        ];
    }

    /**
     * The photo embedded in the contact's card (#2759): its bytes, their type and its version. 404 when the contact is
     * not there or has no such photo; a photo the card only gives an address for is none, and is never fetched.
     *
     * @return array{content_type: string, data: string, version: string}
     */
    public function photo(Actor $actor, string $tenant, string $mailbox, string $book, string $contact): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::CONTACTS_READ);
        if (preg_match(self::BOOK_ID, $book) !== 1 || preg_match(self::CONTACT_ID, $contact) !== 1) {
            throw Failure::notFound('photo');
        }
        $answer = $this->access->ask('contacts/photo', $o['mailbox'], ['address_book' => $book, 'contact' => $contact]);
        self::expectOk($answer, 'photo');
        $type = $answer['body']['content_type'] ?? null;
        $data = $answer['body']['data'] ?? null;
        $bytes = is_string($data) ? base64_decode($data, true) : false;
        $version = self::photoVersion($answer['body']['version'] ?? null);
        if (!in_array($type, self::PHOTO_TYPES, true) || $bytes === false || $bytes === '' || $version === null) {
            throw Failure::unavailable('mail_server_error', 'The mail server could not read the photo now. Try again later.');
        }
        return ['content_type' => $type, 'data' => $bytes, 'version' => $version];
    }

    private static function photoVersion(mixed $v): ?string
    {
        return is_string($v) && preg_match('/\A[0-9a-f]{32}\z/', $v) === 1 ? $v : null;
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

    private static function kind(mixed $v): string
    {
        return is_string($v) && in_array($v, ['individual', 'group', 'org', 'location'], true) ? $v : 'individual';
    }
}
