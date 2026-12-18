<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Time;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;

/**
 * A mailbox's calendars (M7.7, #462; docs/MAILSERVER.md section 7): its calendars, the events of a time range, one
 * event and the invitations that wait for its answer, read from mk-mail with calendars:read; the answer to an
 * invitation (accepted, tentative or declined) with calendars:write. Both scopes are the owners' (the mail trace's
 * rule for personal content, the answer to question 757): neither members nor viewers hold them, and a key holds
 * them only when named. Every answer is in the audit log, with the event's UID and never its title or text.
 *
 * mk-mail stores the answer as the mailbox's own calendar program would (the same checks and the same If-Match), so
 * the organizer gets the reply: inside the server for a mailbox of the same tenant, by mail (iMIP) otherwise.
 */
final class CalendarService
{
    /** The answers an owner can give, as the API names them, and the PARTSTAT each is. */
    public const array ANSWERS = ['accepted' => 'ACCEPTED', 'tentative' => 'TENTATIVE', 'declined' => 'DECLINED'];

    /** A calendar's id (its store id in mk-mail) and an event's (its resource name, base64url). */
    public const string CALENDAR_ID = '/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/';
    public const string EVENT_ID = '/^[A-Za-z0-9_-]{1,400}$/';

    /** The longest time range of one events list, as mk-mail takes it: a year and a day. */
    public const int MAX_RANGE_DAYS = 367;
    public const int DEFAULT_RANGE_DAYS = 30;
    public const int MAX_INSTANCES = 1000;
    public const int DEFAULT_INSTANCES = 200;

    public function __construct(
        private readonly MailboxDataAccess $access,
        private readonly AuditLog $audit,
        private readonly Clock $clock,
    ) {
    }

    /** @return list<array<string, mixed>> */
    public function calendars(Actor $actor, string $tenant, string $mailbox): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::CALENDARS_READ);
        $answer = $this->access->ask('calendars/list', $o['mailbox']);
        $this->expectOk($answer, 'mailbox');
        $out = [];
        foreach (is_array($answer['body']['calendars'] ?? null) ? $answer['body']['calendars'] : [] as $c) {
            if (is_array($c) && is_string($c['id'] ?? null) && preg_match(self::CALENDAR_ID, $c['id']) === 1) {
                $out[] = [
                    'object' => 'calendar',
                    'id' => $c['id'],
                    'mailbox_id' => $o['mailbox']['public_id'],
                    'name' => MailboxDataAccess::text($c['name'] ?? null, 128),
                    'display_name' => MailboxDataAccess::text($c['display_name'] ?? null),
                    'description' => MailboxDataAccess::text($c['description'] ?? null),
                    'color' => preg_match('/^#[0-9A-Fa-f]{6}([0-9A-Fa-f]{2})?$/', (string) ($c['color'] ?? '')) === 1 ? (string) $c['color'] : null,
                    'components' => array_values(array_intersect(MailboxDataAccess::strings($c['components'] ?? null, 5, 10), ['VEVENT', 'VTODO', 'VJOURNAL'])),
                    'events' => is_int($c['objects'] ?? null) ? $c['objects'] : 0,
                    'created_at' => MailboxDataAccess::stamp($c['created'] ?? null),
                ];
            }
        }
        return $out;
    }

    /**
     * The instances of the calendar's events that overlap [from, to), in order of start. from defaults to the start
     * of today (UTC), to to 30 days after from; at most 367 days. A recurring event gives each instance in the range.
     *
     * @param array<string, mixed> $query
     * @return array{data: list<array<string, mixed>>, from: string, to: string, truncated: bool}
     */
    public function events(Actor $actor, string $tenant, string $mailbox, string $calendar, array $query): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::CALENDARS_READ);
        [$from, $to, $limit] = $this->range($query);
        if (preg_match(self::CALENDAR_ID, $calendar) !== 1) {
            throw Failure::notFound('calendar');
        }
        $answer = $this->access->ask('calendars/events', $o['mailbox'], [
            'address' => $o['mailbox']['address'], 'calendar' => $calendar,
            'from' => $from->getTimestamp(), 'to' => $to->getTimestamp(), 'limit' => $limit,
        ]);
        $this->expectOk($answer, 'calendar');
        $data = [];
        foreach (is_array($answer['body']['instances'] ?? null) ? $answer['body']['instances'] : [] as $in) {
            if (!is_array($in) || !is_string($in['event'] ?? null) || preg_match(self::EVENT_ID, $in['event']) !== 1) {
                continue;
            }
            $allDay = ($in['all_day'] ?? false) === true;
            $floating = ($in['floating'] ?? false) === true;
            $data[] = [
                'object' => 'calendar_event_instance',
                'calendar_id' => $calendar,
                'event_id' => $in['event'],
                'uid' => MailboxDataAccess::text($in['uid'] ?? null),
                'summary' => MailboxDataAccess::text($in['summary'] ?? null),
                'location' => MailboxDataAccess::text($in['location'] ?? null),
                'start' => MailboxDataAccess::time($in['start'] ?? null, $allDay, $floating),
                'end' => MailboxDataAccess::time($in['end'] ?? null, $allDay, $floating),
                'all_day' => $allDay,
                'floating' => $floating,
                'recurring' => ($in['recurring'] ?? false) === true,
                'recurrence_id' => is_string($in['recurrence_id'] ?? null) && $in['recurrence_id'] !== '' ? mb_substr($in['recurrence_id'], 0, 40) : null,
                'status' => self::status($in['status'] ?? null),
                'role' => self::role($in['role'] ?? null),
                'partstat' => self::partstat($in['partstat'] ?? null),
            ];
        }
        return [
            'data' => $data,
            'from' => $from->format('Y-m-d\TH:i:s\Z'),
            'to' => $to->format('Y-m-d\TH:i:s\Z'),
            'truncated' => ($answer['body']['truncated'] ?? false) === true,
        ];
    }

    /** @return array<string, mixed> */
    public function event(Actor $actor, string $tenant, string $mailbox, string $calendar, string $event): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::CALENDARS_READ);
        self::ids($calendar, $event);
        $answer = $this->access->ask('calendars/event', $o['mailbox'], ['address' => $o['mailbox']['address'], 'calendar' => $calendar, 'event' => $event]);
        $this->expectOk($answer, 'event');
        return self::eventToApi($answer['body'], $o['mailbox']['public_id']);
    }

    /**
     * The events of every calendar of the mailbox it is invited to and has not answered (NEEDS-ACTION), not cancelled
     * and not over, in order of start.
     *
     * @return array{data: list<array<string, mixed>>, truncated: bool}
     */
    public function invitations(Actor $actor, string $tenant, string $mailbox): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::CALENDARS_READ);
        $answer = $this->access->ask('calendars/invitations', $o['mailbox'], ['address' => $o['mailbox']['address']]);
        $this->expectOk($answer, 'mailbox');
        $data = [];
        foreach (is_array($answer['body']['invitations'] ?? null) ? $answer['body']['invitations'] : [] as $inv) {
            if (is_array($inv) && is_string($inv['event'] ?? null) && preg_match(self::EVENT_ID, $inv['event']) === 1) {
                $data[] = [
                    'object' => 'calendar_invitation',
                    'waiting' => is_int($inv['waiting'] ?? null) && $inv['waiting'] > 0 ? $inv['waiting'] : 1,
                    'event' => self::eventToApi($inv, $o['mailbox']['public_id']),
                ];
            }
        }
        return ['data' => $data, 'truncated' => ($answer['body']['truncated'] ?? false) === true];
    }

    /**
     * Answers an invitation: {answer: accepted|tentative|declined, version?: the event's version as read}. With a
     * version the answer is refused when the event changed since (409 changed: read it again). The answer replaces
     * any earlier one; the organizer gets the reply.
     *
     * @return array{event: array<string, mixed>, replied_to: ?string}
     */
    public function answer(Actor $actor, string $tenant, string $mailbox, string $calendar, string $event, mixed $body): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::CALENDARS_WRITE);
        self::ids($calendar, $event);
        if (!is_array($body)) {
            throw Failure::field('', 'type', 'The body is an object: {"answer": "accepted"}.');
        }
        $errors = [];
        foreach (array_keys($body) as $k) {
            if (!in_array($k, ['answer', 'version'], true)) {
                $errors[] = ['pointer' => '/' . $k, 'code' => 'unknown_field', 'message' => "There is no field \"$k\"."];
            }
        }
        $answerText = $body['answer'] ?? null;
        if (!is_string($answerText) || !isset(self::ANSWERS[$answerText])) {
            $errors[] = ['pointer' => '/answer', 'code' => 'enum', 'message' => 'answer is one of: accepted, tentative (maybe), declined.'];
        }
        $version = $body['version'] ?? null;
        if ($version !== null && (!is_string($version) || preg_match('/^[0-9a-f]{1,64}$/', $version) !== 1)) {
            $errors[] = ['pointer' => '/version', 'code' => 'format', 'message' => 'version is the event\'s version as the API gave it.'];
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        /** @var string $answerText */
        /** @var ?string $version */
        if ($o['mailbox']['deleted_at'] !== null) {
            throw Failure::conflict('mailbox_deleted', 'The mailbox is deleted. Restore it before answering its invitations.');
        }
        $result = $this->access->ask('calendars/answer', $o['mailbox'], [
            'address' => $o['mailbox']['address'], 'calendar' => $calendar, 'event' => $event,
            'answer' => self::ANSWERS[$answerText], 'etag' => $version ?? '',
        ]);
        $code = is_string($result['body']['error'] ?? null) ? $result['body']['error'] : '';
        if ($result['status'] !== 200) {
            throw match (true) {
                $result['status'] === 404 => Failure::notFound('event'),
                $code === 'changed' => Failure::conflict('changed', 'The event changed since it was read (the organizer updated it, or the mailbox answered from a calendar program). Read it again and answer then.'),
                $code === 'not_invited' => Failure::conflict('not_invited', 'The mailbox is not an attendee of this event (it may organize it), so there is nothing to answer.'),
                $code === 'refused' => Failure::conflict('refused', 'The calendar would not store the answer (it is full, or its copy of the event breaks a rule now).'),
                default => Failure::unavailable('mail_server_error', 'The mail server could not store the answer now. Try again later.'),
            };
        }
        $ev = is_array($result['body']['event'] ?? null) ? self::eventToApi($result['body']['event'], $o['mailbox']['public_id']) : null;
        if ($ev === null) {
            throw Failure::unavailable('mail_server_error', 'The mail server did not say what it stored.');
        }
        $repliedTo = is_string($result['body']['replied_to'] ?? null) && $result['body']['replied_to'] !== '' ? mb_substr($result['body']['replied_to'], 0, 254) : null;
        $this->audit->record($actor, $o['tenant']->id, 'calendar_invitation.answered', 'mailbox', $o['mailbox']['public_id'], [
            'calendar_id' => $calendar, 'event_uid' => mb_substr((string) $ev['uid'], 0, 200), 'answer' => $answerText,
            'replied_to' => $repliedTo, 'via' => 'calendar_events.answer',
        ]);
        return ['event' => $ev, 'replied_to' => $repliedTo];
    }

    /**
     * @param array<string, mixed> $query
     * @return array{0: \DateTimeImmutable, 1: \DateTimeImmutable, 2: int}
     */
    private function range(array $query): array
    {
        $errors = [];
        $utc = new \DateTimeZone('UTC');
        $parse = static function (string $name) use ($query, $utc, &$errors): ?\DateTimeImmutable {
            $v = $query[$name] ?? null;
            if ($v === null || $v === '') {
                return null;
            }
            $db = is_string($v) ? Time::fromApi($v) : null;
            if ($db === null) {
                $errors[] = ['pointer' => '/' . $name, 'code' => 'format', 'message' => "$name is an RFC 3339 time, such as 2027-01-04T00:00:00Z."];
                return null;
            }
            return new \DateTimeImmutable(substr($db, 0, 19), $utc);
        };
        $from = $parse('from');
        $to = $parse('to');
        $limitRaw = $query['limit'] ?? self::DEFAULT_INSTANCES;
        $limit = is_int($limitRaw) || (is_string($limitRaw) && preg_match('/^\d{1,4}$/', $limitRaw) === 1) ? (int) $limitRaw : 0;
        if ($limit < 1 || $limit > self::MAX_INSTANCES) {
            $errors[] = ['pointer' => '/limit', 'code' => 'range', 'message' => 'limit is a whole number from 1 to ' . self::MAX_INSTANCES . '.'];
        }
        $from ??= $this->clock->now()->setTimezone($utc)->setTime(0, 0);
        $to ??= $from->modify('+' . self::DEFAULT_RANGE_DAYS . ' days');
        if ($errors === [] && $to <= $from) {
            $errors[] = ['pointer' => '/to', 'code' => 'range', 'message' => 'to comes after from.'];
        } elseif ($errors === [] && $to->getTimestamp() - $from->getTimestamp() > self::MAX_RANGE_DAYS * 86400) {
            $errors[] = ['pointer' => '/to', 'code' => 'range', 'message' => 'The range is at most ' . self::MAX_RANGE_DAYS . ' days.'];
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        return [$from, $to, $limit];
    }

    private static function ids(string $calendar, string $event): void
    {
        if (preg_match(self::CALENDAR_ID, $calendar) !== 1) {
            throw Failure::notFound('calendar');
        }
        if (preg_match(self::EVENT_ID, $event) !== 1) {
            throw Failure::notFound('event');
        }
    }

    /** @param array{status: int, body: array<string, mixed>} $answer */
    private function expectOk(array $answer, string $what): void
    {
        if ($answer['status'] === 404) {
            throw Failure::notFound($what);
        }
        if ($answer['status'] !== 200) {
            throw Failure::unavailable('mail_server_error', 'The mail server could not read the mailbox now. Try again later.');
        }
    }

    /**
     * An event from mk-mail as the API shows it. The organizer's and attendees' names are what the organizer wrote.
     *
     * @param array<array-key, mixed> $e
     * @return array<string, mixed>
     */
    public static function eventToApi(array $e, string $mailboxPublicId): array
    {
        $allDay = ($e['all_day'] ?? false) === true;
        $floating = ($e['floating'] ?? false) === true;
        $person = static function (mixed $p): ?array {
            if (!is_array($p) || !is_string($p['address'] ?? null)) {
                return null;
            }
            return [
                'address' => mb_substr($p['address'], 0, 254),
                'name' => is_string($p['name'] ?? null) && $p['name'] !== '' ? mb_substr($p['name'], 0, 200) : null,
                'partstat' => self::partstat($p['partstat'] ?? null),
                'role' => is_string($p['role'] ?? null) && $p['role'] !== '' ? mb_substr($p['role'], 0, 40) : null,
                'self' => ($p['self'] ?? false) === true,
            ];
        };
        $attendees = [];
        foreach (is_array($e['attendees'] ?? null) ? array_slice($e['attendees'], 0, 200) : [] as $a) {
            if (($p = $person($a)) !== null) {
                $attendees[] = $p;
            }
        }
        $organizer = $person($e['organizer'] ?? null);
        if ($organizer !== null) {
            unset($organizer['partstat'], $organizer['role']);
        }
        return [
            'object' => 'calendar_event',
            'id' => MailboxDataAccess::text($e['event'] ?? null, 400),
            'calendar_id' => MailboxDataAccess::text($e['calendar'] ?? null, 36),
            'mailbox_id' => $mailboxPublicId,
            'uid' => MailboxDataAccess::text($e['uid'] ?? null),
            'version' => is_string($e['etag'] ?? null) && preg_match('/^[0-9a-f]{1,64}$/', $e['etag']) === 1 ? $e['etag'] : null,
            'summary' => MailboxDataAccess::text($e['summary'] ?? null),
            'description' => MailboxDataAccess::text($e['description'] ?? null, 8000),
            'location' => MailboxDataAccess::text($e['location'] ?? null),
            'start' => MailboxDataAccess::time($e['start'] ?? null, $allDay, $floating),
            'end' => MailboxDataAccess::time($e['end'] ?? null, $allDay, $floating),
            'all_day' => $allDay,
            'floating' => $floating,
            'timezone' => is_string($e['timezone'] ?? null) && $e['timezone'] !== '' ? mb_substr($e['timezone'], 0, 100) : null,
            'recurrence' => is_string($e['recurrence'] ?? null) && $e['recurrence'] !== '' ? mb_substr($e['recurrence'], 0, 500) : null,
            'overrides' => is_int($e['overrides'] ?? null) ? max(0, $e['overrides']) : 0,
            'status' => self::status($e['status'] ?? null),
            'role' => self::role($e['role'] ?? null),
            'partstat' => self::partstat($e['partstat'] ?? null),
            'organizer' => $organizer,
            'attendees' => $attendees,
            'more_attendees' => is_int($e['more_attendees'] ?? null) ? max(0, $e['more_attendees']) : 0,
            'unverified_organizer' => ($e['unverified'] ?? false) === true,
            'updated_at' => MailboxDataAccess::stamp($e['modified'] ?? null),
        ];
    }

    private static function status(mixed $v): ?string
    {
        return is_string($v) && in_array($v, ['TENTATIVE', 'CONFIRMED', 'CANCELLED'], true) ? strtolower($v) : null;
    }

    private static function role(mixed $v): ?string
    {
        return $v === 'organizer' || $v === 'attendee' ? $v : null;
    }

    /** A PARTSTAT as the API names it: needs_action, accepted, tentative, declined, delegated; null otherwise. */
    private static function partstat(mixed $v): ?string
    {
        return is_string($v) && in_array($v, ['NEEDS-ACTION', 'ACCEPTED', 'TENTATIVE', 'DECLINED', 'DELEGATED'], true) ? strtolower(str_replace('-', '_', $v)) : null;
    }
}
