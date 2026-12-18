<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\ApiResult;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Tenancy\Scope;

/**
 * A mailbox's calendar and contacts screens (M7.7, #462), through calendars.list, calendar_events.list, .get and
 * .answer, calendar_invitations.list, address_books.list, contacts.list and .get. The mailbox's *Calendar* page lists
 * the invitations that wait for its answer (Accept, Maybe, Decline) and its events a week or a month at a time; an
 * event opens on a page of its own with its organizer and attendees. *Contacts* searches its address books; a
 * contact opens on a page of its own. *Notes* (#741, notes.list and .get) lists its notes, the last changed first;
 * a note opens on a page of its own, as plain text. Read only but for the answer and the import of a calendar or
 * contacts file on the Calendar and Contacts pages (M8.6, #471: calendars.import, address_books.import). Only the
 * tenant's owners (and operators) hold the scopes; the API says no to anyone else, and the page says so.
 */
final class CalendarPages
{
    public const array ANSWER_LABELS = ['accepted' => 'Accept', 'tentative' => 'Maybe', 'declined' => 'Decline'];
    public const array PARTSTAT_LABELS = ['needs_action' => 'Not answered', 'accepted' => 'Accepted', 'tentative' => 'Maybe', 'declined' => 'Declined', 'delegated' => 'Delegated'];
    public const array VIEWS = ['week' => 7, 'month' => 31];
    private const int CONTACTS_PAGE = 50;
    private const int NOTES_PAGE = 50;
    /** The import's limits, as the API states them (calendars.import, address_books.import); the API checks again. */
    private const string STORE_ID = '/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/';
    private const int MAX_FILE_BYTES = 10 * 1024 * 1024;
    private const int MAX_NAME_BYTES = 200;

    public function __construct(private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        $m = '/tenants/{tenant}/mailboxes/{mailbox}';
        return [
            ['GET', "$m/calendar", 'calendar'],
            ['GET', "$m/calendar/{calendar}/{event}", 'event'],
            ['POST', "$m/calendar/{calendar}/{event}/answer", 'answer'],
            ['POST', "$m/calendar/import", 'importCalendar'],
            ['GET', "$m/contacts", 'contacts'],
            ['POST', "$m/contacts/import", 'importContacts'],
            ['GET', "$m/contacts/{book}/{contact}", 'contact'],
            ['GET', "$m/notes", 'notes'],
            ['GET', "$m/notes/{note}", 'note'],
        ];
    }

    /**
     * The mailbox's notes, the last changed first, searched by title or folder, 50 a page (#741).
     *
     * @param array<string, string> $params
     */
    public function notes(Request $r, array $params, UiContext $ctx): Response
    {
        $ids = ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']];
        [$mailbox, $fail] = $this->mailbox($ctx, $ids);
        if ($mailbox === null) {
            return $fail;
        }
        $at = self::at($params);
        $q = is_string($r->query['q'] ?? null) ? mb_substr(trim($r->query['q']), 0, 200) : '';
        $cursor = is_string($r->query['cursor'] ?? null) && preg_match('/^o[0-9]{1,6}$/', $r->query['cursor']) === 1 ? $r->query['cursor'] : null;
        $result = $ctx->call('notes.list', $ids, array_filter(['q' => $q, 'limit' => self::NOTES_PAGE, 'cursor' => $cursor], static fn (mixed $v): bool => $v !== null && $v !== ''));
        if ($result->status === 403) {
            return $this->pages->failure($ctx, self::ownersOnly('notes'));
        }
        $problem = $result->ok() ? null : self::problem($result);
        $body = $result->ok() ? self::plain($result->body) : [];
        $rows = [];
        foreach ($body['data'] ?? [] as $n) {
            $rows[] = $n + ['href' => "$at/notes/" . rawurlencode((string) $n['id'])];
        }
        $next = $body['next_cursor'] ?? null;
        $page = static fn (?string $c) => "$at/notes?" . http_build_query(array_filter(['q' => $q, 'cursor' => $c], static fn (mixed $v): bool => $v !== null && $v !== ''));
        return $this->pages->page($ctx, 'notes/index.twig', [
            'title' => 'Notes of ' . $mailbox['address'],
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'mailboxes'),
            'mailbox' => $mailbox,
            'mailbox_href' => $at,
            'base' => "$at/notes",
            'problem' => $problem,
            'q' => $q,
            'rows' => $rows,
            'total' => (int) ($body['total'] ?? 0),
            'next_href' => is_string($next) ? $page($next) : null,
            'first_href' => $cursor !== null ? $page(null) : null,
        ]);
    }

    /** @param array<string, string> $params */
    public function note(Request $r, array $params, UiContext $ctx): Response
    {
        $ids = ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']];
        [$mailbox, $fail] = $this->mailbox($ctx, $ids);
        if ($mailbox === null) {
            return $fail;
        }
        $result = $ctx->call('notes.get', $ids + ['note' => $params['note']]);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, match ($result->status) {
                403 => self::ownersOnly('notes'),
                404 => new ApiResult(404, ['detail' => 'No such note in this mailbox. It may have been removed or moved since.']),
                default => $result,
            });
        }
        $note = self::plain($result->body);
        $at = self::at($params);
        return $this->pages->page($ctx, 'notes/show.twig', [
            'title' => ($note['title'] ?? '') !== '' ? (string) $note['title'] : 'Note',
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'mailboxes'),
            'mailbox' => $mailbox,
            'mailbox_href' => $at,
            'notes_href' => "$at/notes",
            'note' => $note,
        ]);
    }

    /**
     * The invitations, then the chosen calendar's events from a day (today by default) for a week or a month.
     *
     * @param array<string, string> $params
     */
    public function calendar(Request $r, array $params, UiContext $ctx): Response
    {
        $ids = ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']];
        [$mailbox, $fail] = $this->mailbox($ctx, $ids);
        if ($mailbox === null) {
            return $fail;
        }
        $at = self::at($params);
        $calendars = $ctx->call('calendars.list', $ids);
        if ($calendars->status === 403) {
            return $this->pages->failure($ctx, self::ownersOnly('calendars'));
        }
        $problem = $calendars->ok() ? null : self::problem($calendars);
        $list = $calendars->ok() ? self::plain($calendars->body)['data'] ?? [] : [];
        $events = array_values(array_filter($list, static fn (array $c): bool => in_array('VEVENT', $c['components'] ?? [], true)));
        $wanted = $r->query['cal'] ?? null;
        $chosen = null;
        foreach ($events as $c) {
            if ($c['id'] === $wanted) {
                $chosen = $c;
            }
        }
        $chosen ??= $events[0] ?? null;

        $view = is_string($r->query['view'] ?? null) && isset(self::VIEWS[$r->query['view']]) ? $r->query['view'] : 'week';
        $day = self::day($r->query['from'] ?? null) ?? new \DateTimeImmutable('today', new \DateTimeZone('UTC'));
        if ($view === 'month') {
            $day = $day->modify('first day of this month');
        }
        $until = $view === 'month' ? $day->modify('first day of next month') : $day->modify('+7 days');

        $days = [];
        $truncated = false;
        if ($chosen !== null) {
            $result = $ctx->call('calendar_events.list', $ids + ['calendar' => (string) $chosen['id']], [
                'from' => $day->format('Y-m-d\TH:i:s\Z'), 'to' => $until->format('Y-m-d\TH:i:s\Z'), 'limit' => 1000,
            ]);
            if ($result->ok()) {
                $body = self::plain($result->body);
                $truncated = ($body['truncated'] ?? false) === true;
                foreach ($body['data'] ?? [] as $in) {
                    $date = substr((string) ($in['start'] ?? ''), 0, 10);
                    $days[$date][] = $in + [
                        'href' => "$at/calendar/" . rawurlencode((string) $chosen['id']) . '/' . rawurlencode((string) $in['event_id']),
                        'when' => self::when($in),
                    ];
                }
                ksort($days);
            } else {
                $problem ??= self::problem($result);
            }
        }
        $invitations = [];
        $invitationsTruncated = false;
        if ($problem === null) {
            $inv = $ctx->call('calendar_invitations.list', $ids);
            if ($inv->ok()) {
                $body = self::plain($inv->body);
                $invitationsTruncated = ($body['truncated'] ?? false) === true;
                foreach ($body['data'] ?? [] as $i) {
                    $e = (array) ($i['event'] ?? []);
                    $invitations[] = $e + [
                        'waiting' => (int) ($i['waiting'] ?? 1),
                        'href' => "$at/calendar/" . rawurlencode((string) $e['calendar_id']) . '/' . rawurlencode((string) $e['id']),
                        'answer_action' => "$at/calendar/" . rawurlencode((string) $e['calendar_id']) . '/' . rawurlencode((string) $e['id']) . '/answer',
                        'when' => self::when($e),
                    ];
                }
            }
        }
        $here = static fn (\DateTimeImmutable $from, string $v) => "$at/calendar?" . http_build_query(array_filter(['cal' => $chosen['id'] ?? null, 'view' => $v, 'from' => $from->format('Y-m-d')]));
        $step = $view === 'month' ? '1 month' : '7 days';
        return $this->pages->page($ctx, 'calendars/index.twig', [
            'title' => 'Calendar of ' . $mailbox['address'],
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'mailboxes'),
            'mailbox' => $mailbox,
            'mailbox_href' => $at,
            'contacts_href' => "$at/contacts",
            'problem' => $problem,
            'calendars' => $events,
            'chosen' => $chosen,
            'view' => $view,
            'from' => $day,
            'until' => $until->modify('-1 day'),
            'days' => $days,
            'truncated' => $truncated,
            'invitations' => $invitations,
            'invitations_truncated' => $invitationsTruncated,
            'prev_href' => $here($day->modify("-$step"), $view),
            'next_href' => $here($day->modify("+$step"), $view),
            'today_href' => $here(new \DateTimeImmutable('today', new \DateTimeZone('UTC')), $view),
            'week_href' => $here($day, 'week'),
            'month_href' => $here($day, 'month'),
            'answers' => self::ANSWER_LABELS,
            'partstats' => self::PARTSTAT_LABELS,
            'calendar_base' => "$at/calendar",
            'import_action' => $this->canImport($ctx, $params, $mailbox) ? "$at/calendar/import" : null,
        ]);
    }

    /**
     * A calendar file (.ics) uploaded on the calendar page, through calendars.import: into the calendar shown, or a
     * new one; what became of it is said on the page it goes back to.
     *
     * @param array<string, string> $params
     */
    public function importCalendar(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->importFile($r, $params, $ctx, true);
    }

    /**
     * A contacts file (.vcf) uploaded on the contacts page, through address_books.import.
     *
     * @param array<string, string> $params
     */
    public function importContacts(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->importFile($r, $params, $ctx, false);
    }

    /** @param array<string, string> $params */
    private function importFile(Request $r, array $params, UiContext $ctx, bool $calendar): Response
    {
        $at = self::at($params);
        $page = $calendar ? "$at/calendar" : "$at/contacts";
        $key = $calendar ? 'cal' : 'book';
        $into = $r->formString('into');
        $back = static fn (?string $id): string => $page . ($id !== null && preg_match(self::STORE_ID, $id) === 1 ? '?' . http_build_query([$key => $id]) : '');
        $file = $r->files['file'] ?? null;
        $error = match (true) {
            $file === null, $file['error'] === UPLOAD_ERR_NO_FILE => 'Choose a file to import.',
            in_array($file['error'], [UPLOAD_ERR_INI_SIZE, UPLOAD_ERR_FORM_SIZE], true), $file['size'] > self::MAX_FILE_BYTES => 'The file is larger than 10 MB. Export a shorter time span, or split it.',
            $file['error'] !== UPLOAD_ERR_OK || $file['bytes'] === null => 'The upload did not arrive whole. Try again.',
            default => null,
        };
        if ($error !== null) {
            $this->pages->notify($ctx, 'error', $error);
            return Response::redirect($back($into));
        }
        $target = $calendar ? 'calendar' : 'address_book';
        $body = ['data' => (string) $file['bytes'], 'on_conflict' => $r->formString('replace') === '1' ? 'replace' : 'skip'];
        if ($into === 'new') {
            $body[$calendar ? 'new_calendar' : 'new_address_book'] = true;
            $name = trim($r->formString('name'));
            if ($name !== '') {
                $body['name'] = mb_strcut(preg_replace('/[\x00-\x1f\x7f]/', ' ', $name) ?? '', 0, self::MAX_NAME_BYTES, 'UTF-8');
            }
        } elseif (preg_match(self::STORE_ID, $into) === 1) {
            $body[$target] = $into;
        }
        $result = $ctx->call($calendar ? 'calendars.import' : 'address_books.import', ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']], [], (object) $body);
        if (!$result->ok()) {
            $errors = FormInput::errors($result);
            $this->pages->notify($ctx, 'error', match (true) {
                $result->status === 403 => 'Only the tenant\'s owners may import into a mailbox.',
                $result->status === 503 => 'The mail server cannot take the file now. Try again in a while.',
                default => (string) ($errors['data'] ?? $errors['name'] ?? $result->body['detail'] ?? 'The file could not be imported.'),
            });
            return Response::redirect($back($into === 'new' ? null : $into));
        }
        $out = self::plain($result->body);
        $this->pages->notify($ctx, ((int) ($out['not_imported'] ?? 0)) > 0 ? 'error' : 'ok', self::importSummary($out, $calendar));
        return Response::redirect($back(is_string($out[$target . '_id'] ?? null) ? $out[$target . '_id'] : null));
    }

    /**
     * What an import did, in a sentence or two: what was added, what was there already, and what was left out and why.
     *
     * @param array<string, mixed> $out
     */
    public static function importSummary(array $out, bool $calendar): string
    {
        $thing = $calendar ? ['event', 'events'] : ['contact', 'contacts'];
        $n = static fn (int $c, string $one, string $many): string => number_format($c) . ' ' . ($c === 1 ? $one : $many);
        $objects = (int) ($out['objects'] ?? 0);
        if ($objects === 0) {
            return 'The file holds no ' . $thing[1] . ' to import.';
        }
        $parts = [];
        foreach (['created' => 'added', 'replaced' => 'replaced', 'unchanged' => 'already the same', 'existing' => 'already there, left as they were'] as $k => $said) {
            if (((int) ($out[$k] ?? 0)) > 0) {
                $parts[] = number_format((int) $out[$k]) . ' ' . $said;
            }
        }
        $text = 'The file holds ' . $n($objects, $thing[0], $thing[1]) . ($parts === [] ? '.' : ': ' . implode(', ', $parts) . '.');
        if (($out[($calendar ? 'calendar' : 'address_book') . '_created'] ?? false) === true) {
            $text .= ' They went into a new ' . ($calendar ? 'calendar' : 'address book') . (is_string($out[($calendar ? 'calendar' : 'address_book') . '_name'] ?? null) ? ', "' . $out[($calendar ? 'calendar' : 'address_book') . '_name'] . '"' : '') . '.';
        }
        $reasons = [
            'invalid' => 'not valid', 'unsupported' => 'of a kind a calendar does not keep (such as free-busy)', 'too_large' => 'too large',
            'too_many_attendees' => 'with more attendees than an event may have', 'full' => 'beyond what the ' . ($calendar ? 'calendar' : 'address book') . ' or mailbox holds',
            'elsewhere' => 'already in another of the mailbox\'s calendars', 'version_2_1' => 'in vCard 2.1, which is not read (export as vCard 3.0 or 4.0)',
        ];
        $left = [];
        foreach ((array) ($out['reasons'] ?? []) as $k => $c) {
            if (isset($reasons[$k]) && is_int($c) && $c > 0) {
                $left[] = number_format($c) . ' ' . $reasons[$k];
            }
        }
        if ($left !== []) {
            $text .= ' Not imported: ' . implode('; ', $left) . '.';
        }
        return $text;
    }

    /** @param array<string, string> $params @param array<string, mixed> $mailbox */
    private function canImport(UiContext $ctx, array $params, array $mailbox): bool
    {
        return $ctx->can(Scope::MAILBOX_IMPORTS_WRITE, $params['tenant']) && ($mailbox['deleted_at'] ?? null) === null && ($mailbox['kind'] ?? 'user') === 'user';
    }

    /** @param array<string, string> $params */
    public function event(Request $r, array $params, UiContext $ctx): Response
    {
        $ids = ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']];
        [$mailbox, $fail] = $this->mailbox($ctx, $ids);
        if ($mailbox === null) {
            return $fail;
        }
        $result = $ctx->call('calendar_events.get', $ids + ['calendar' => $params['calendar'], 'event' => $params['event']]);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, match ($result->status) {
                403 => self::ownersOnly('calendars'),
                404 => new ApiResult(404, ['detail' => 'No such event in this calendar. It may have been removed or moved since.']),
                default => $result,
            });
        }
        $event = self::plain($result->body);
        $at = self::at($params);
        return $this->pages->page($ctx, 'calendars/event.twig', [
            'title' => ($event['summary'] ?? '') !== '' ? (string) $event['summary'] : 'Event',
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'mailboxes'),
            'mailbox' => $mailbox,
            'mailbox_href' => $at,
            'calendar_href' => "$at/calendar?" . http_build_query(['cal' => $params['calendar'], 'from' => substr((string) ($event['start'] ?? ''), 0, 10)]),
            'event' => $event,
            'when' => self::when($event),
            'answer_action' => "$at/calendar/" . rawurlencode($params['calendar']) . '/' . rawurlencode($params['event']) . '/answer',
            'can_answer' => ($event['role'] ?? null) === 'attendee' && $ctx->can(Scope::CALENDARS_WRITE, $params['tenant']) && $mailbox['deleted_at'] === null,
            'answers' => self::ANSWER_LABELS,
            'partstats' => self::PARTSTAT_LABELS,
        ]);
    }

    /**
     * Accept, Maybe or Decline, from the calendar page or the event's page (back says which), with the version the
     * page showed, so an event that changed since is not answered blind.
     *
     * @param array<string, string> $params
     */
    public function answer(Request $r, array $params, UiContext $ctx): Response
    {
        $answer = $r->formString('answer');
        $version = $r->formString('version');
        $at = self::at($params);
        $back = $r->formString('back') === 'event'
            ? "$at/calendar/" . rawurlencode($params['calendar']) . '/' . rawurlencode($params['event'])
            : "$at/calendar";
        if (!isset(self::ANSWER_LABELS[$answer])) {
            $this->pages->notify($ctx, 'error', 'Choose Accept, Maybe or Decline.');
            return Response::redirect($back);
        }
        $body = ['answer' => $answer] + (preg_match('/^[0-9a-f]{1,64}$/', $version) === 1 ? ['version' => $version] : []);
        $result = $ctx->call('calendar_events.answer', $params, [], $body);
        if ($result->ok()) {
            $to = $result->body['replied_to'] ?? null;
            $said = ['accepted' => 'Accepted', 'tentative' => 'Answered maybe', 'declined' => 'Declined'][$answer];
            $this->pages->notify($ctx, 'ok', $said . (is_string($to) && $to !== '' ? ". The organizer, $to, gets the answer." : '. The organizer\'s calendar program sends its own replies, so none was sent.'));
        } else {
            $this->pages->notify($ctx, 'error', match (true) {
                $result->status === 403 => 'Only the tenant\'s owners may answer a mailbox\'s invitations.',
                ($result->body['code'] ?? null) === 'changed' => 'The event changed since this page showed it. Look at it again, then answer.',
                $result->status === 503 => 'The mail server cannot be reached now. Try again in a while.',
                default => (string) ($result->body['detail'] ?? 'That did not work.'),
            });
        }
        return Response::redirect($back);
    }

    /**
     * The chosen address book's contacts, searched, 50 a page.
     *
     * @param array<string, string> $params
     */
    public function contacts(Request $r, array $params, UiContext $ctx): Response
    {
        $ids = ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']];
        [$mailbox, $fail] = $this->mailbox($ctx, $ids);
        if ($mailbox === null) {
            return $fail;
        }
        $at = self::at($params);
        $books = $ctx->call('address_books.list', $ids);
        if ($books->status === 403) {
            return $this->pages->failure($ctx, self::ownersOnly('contacts'));
        }
        $problem = $books->ok() ? null : self::problem($books);
        $list = $books->ok() ? self::plain($books->body)['data'] ?? [] : [];
        $wanted = $r->query['book'] ?? null;
        $chosen = null;
        foreach ($list as $b) {
            if ($b['id'] === $wanted) {
                $chosen = $b;
            }
        }
        $chosen ??= $list[0] ?? null;
        $q = is_string($r->query['q'] ?? null) ? mb_substr(trim($r->query['q']), 0, 200) : '';
        $cursor = is_string($r->query['cursor'] ?? null) && preg_match('/^o[0-9]{1,6}$/', $r->query['cursor']) === 1 ? $r->query['cursor'] : null;
        $rows = [];
        $total = 0;
        $next = null;
        $truncated = false;
        if ($chosen !== null) {
            $result = $ctx->call('contacts.list', $ids + ['book' => (string) $chosen['id']], array_filter(['q' => $q, 'limit' => self::CONTACTS_PAGE, 'cursor' => $cursor], static fn (mixed $v): bool => $v !== null && $v !== ''));
            if ($result->ok()) {
                $body = self::plain($result->body);
                $total = (int) ($body['total'] ?? 0);
                $truncated = ($body['truncated'] ?? false) === true;
                $next = $body['next_cursor'] ?? null;
                foreach ($body['data'] ?? [] as $c) {
                    $rows[] = $c + ['href' => "$at/contacts/" . rawurlencode((string) $chosen['id']) . '/' . rawurlencode((string) $c['id'])];
                }
            } else {
                $problem ??= self::problem($result);
            }
        }
        $page = static fn (?string $c) => "$at/contacts?" . http_build_query(array_filter(['book' => $chosen['id'] ?? null, 'q' => $q, 'cursor' => $c], static fn (mixed $v): bool => $v !== null && $v !== ''));
        return $this->pages->page($ctx, 'contacts/index.twig', [
            'title' => 'Contacts of ' . $mailbox['address'],
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'mailboxes'),
            'mailbox' => $mailbox,
            'mailbox_href' => $at,
            'calendar_href' => "$at/calendar",
            'base' => "$at/contacts",
            'problem' => $problem,
            'books' => $list,
            'chosen' => $chosen,
            'q' => $q,
            'rows' => $rows,
            'total' => $total,
            'truncated' => $truncated,
            'next_href' => is_string($next) ? $page($next) : null,
            'first_href' => $cursor !== null ? $page(null) : null,
            'import_action' => $this->canImport($ctx, $params, $mailbox) ? "$at/contacts/import" : null,
        ]);
    }

    /** @param array<string, string> $params */
    public function contact(Request $r, array $params, UiContext $ctx): Response
    {
        $ids = ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']];
        [$mailbox, $fail] = $this->mailbox($ctx, $ids);
        if ($mailbox === null) {
            return $fail;
        }
        $result = $ctx->call('contacts.get', $ids + ['book' => $params['book'], 'contact' => $params['contact']]);
        if (!$result->ok()) {
            return $this->pages->failure($ctx, match ($result->status) {
                403 => self::ownersOnly('contacts'),
                404 => new ApiResult(404, ['detail' => 'No such contact in this address book. It may have been removed since.']),
                default => $result,
            });
        }
        $contact = self::plain($result->body);
        $at = self::at($params);
        return $this->pages->page($ctx, 'contacts/show.twig', [
            'title' => ($contact['name'] ?? '') !== '' ? (string) $contact['name'] : 'Contact',
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'mailboxes'),
            'mailbox' => $mailbox,
            'mailbox_href' => $at,
            'contacts_href' => "$at/contacts?" . http_build_query(['book' => $params['book']]),
            'contact' => $contact,
        ]);
    }

    /**
     * The mailbox, for the page's heading and links; or the page that says why there is none.
     *
     * @param array{tenant: string, mailbox: string} $ids
     * @return array{0: ?array<string, mixed>, 1: Response}
     */
    private function mailbox(UiContext $ctx, array $ids): array
    {
        $result = $ctx->call('mailboxes.get', $ids);
        if (!$result->ok()) {
            return [null, $this->pages->failure($ctx, $result)];
        }
        return [self::plain($result->body), Response::redirect('/')];
    }

    /**
     * When an instance or event happens, in words: the API's times are UTC, a date for all day, a wall time when floating.
     *
     * @param array<array-key, mixed> $e
     */
    public static function when(array $e): string
    {
        $start = is_string($e['start'] ?? null) ? $e['start'] : null;
        $end = is_string($e['end'] ?? null) ? $e['end'] : null;
        if ($start === null) {
            return 'No time given';
        }
        $utc = new \DateTimeZone('UTC');
        try {
            $s = new \DateTimeImmutable($start, $utc);
            $t = $end !== null ? new \DateTimeImmutable($end, $utc) : null;
        } catch (\Exception) {
            return $start;
        }
        if (($e['all_day'] ?? false) === true) {
            $last = $t !== null && $t > $s ? $t->modify('-1 day') : $s;
            return $last->format('Y-m-d') === $s->format('Y-m-d') ? $s->format('D j M Y') . ', all day' : $s->format('D j M') . ' to ' . $last->format('D j M Y') . ', all day';
        }
        $zone = ($e['floating'] ?? false) === true ? ' (local time)' : ' UTC';
        if ($t === null || $t == $s) {
            return $s->format('D j M Y, H:i') . $zone;
        }
        return $t->format('Y-m-d') === $s->format('Y-m-d')
            ? $s->format('D j M Y, H:i') . '–' . $t->format('H:i') . $zone
            : $s->format('D j M Y, H:i') . ' to ' . $t->format('D j M Y, H:i') . $zone;
    }

    /** A day from the page's query (YYYY-MM-DD), or null. */
    private static function day(mixed $v): ?\DateTimeImmutable
    {
        if (!is_string($v) || preg_match('/^(\d{4})-(\d{2})-(\d{2})$/', $v, $m) !== 1 || !checkdate((int) $m[2], (int) $m[3], (int) $m[1]) || (int) $m[1] < 1970 || (int) $m[1] > 9998) {
            return null;
        }
        return new \DateTimeImmutable($v . 'T00:00:00', new \DateTimeZone('UTC'));
    }

    /** What the page says when the mail server cannot give the calendars or contacts. */
    private static function problem(ApiResult $result): string
    {
        return match ($result->body['code'] ?? null) {
            'calendars_unavailable' => 'The mail server does not serve calendars yet (its CalDAV listener is off), so this mailbox has none to show.',
            'contacts_unavailable' => 'The mail server cannot read address books here yet, so this mailbox has none to show.',
            'notes_unavailable' => 'The mail server cannot read its mail store now, so this mailbox\'s notes cannot be shown.',
            'mail_server_unavailable' => 'The mail server cannot be reached now. Try again in a while.',
            default => (string) ($result->body['detail'] ?? 'The mail server could not read this mailbox now.'),
        };
    }

    private static function ownersOnly(string $what): ApiResult
    {
        return new ApiResult(403, ['detail' => "A mailbox's $what are for the tenant's owners: they are its user's own. Ask an owner if you need to look."]);
    }

    /** @param array<string, string> $params */
    private static function at(array $params): string
    {
        return '/tenants/' . rawurlencode($params['tenant']) . '/mailboxes/' . rawurlencode($params['mailbox']);
    }

    /** @return array<string, mixed> */
    private static function plain(mixed $body): array
    {
        $decoded = json_decode((string) json_encode($body), true);
        return is_array($decoded) ? $decoded : [];
    }
}
