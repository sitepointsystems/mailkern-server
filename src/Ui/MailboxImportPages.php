<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\ApiResult;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\MailServer\Import\MailServerMicrosoft365Source;
use Mailkern\Tenancy\Scope;

/**
 * "Import mail" on a mailbox (M8.5 slice I4, work item #898): the page where the tenant's owners bring a mailbox's mail
 * over from Microsoft 365 or another IMAP server, all through the API (mailbox_imports.*), which only owners reach.
 *
 * - With no import under way it shows the form: Microsoft 365 (a sign-in with a code) or an IMAP server (host, port,
 *   user name, password).
 * - While a Microsoft 365 import waits for its sign-in, it shows the code, where to enter it and until when, with a
 *   copy button.
 * - While an import is queued, running or paused, it shows its progress (folders done of all, messages, bytes, errors)
 *   and its last error, and Pause, Resume and Cancel (Cancel behind a modal). The page reloads itself every few
 *   seconds while something is happening.
 * - When the last one has ended: a report of it (what came over, the errors, why it ended) and "Catch up", which starts
 *   the same import again; the engine's ledger in the mailbox keeps anything from being stored twice, so only what is
 *   new at the source comes over. For IMAP the password is asked again: it was dropped when the import ended.
 *
 * Below, every import of the mailbox, newest first. An error is the engine's own description, never content of a
 * message; a password typed into the form is never put back into the page.
 */
final class MailboxImportPages
{
    public const array SOURCE_LABELS = ['microsoft_365' => 'Microsoft 365', 'imap' => 'IMAP server'];

    public const array STATE_LABELS = [
        'waiting_for_sign_in' => 'Waiting for the sign-in',
        'queued' => 'Queued',
        'running' => 'Running',
        'paused' => 'Paused',
        'finished' => 'Finished',
        'cancelled' => 'Cancelled',
        'failed' => 'Failed',
    ];

    /** What a state_reason means for the person on the page, and what to do next. */
    public const array REASONS = [
        'by_person' => 'A person did this here or through the API.',
        'quota_full' => 'The mailbox is full. Raise its quota or make room in it, then resume: the import goes on where it stopped.',
        'sign_in_declined' => 'The sign-in was declined at the source. Start again for a new code.',
        'sign_in_expired' => 'The code was not entered in time. Start again for a new code.',
        'sign_in_refused' => 'The source refused the sign-in. Check the account and start again.',
        'sign_in_revoked' => 'The source no longer accepts the sign-in (it was revoked, or the password changed). Start again to sign in anew: what came over stays and is not imported twice.',
        'certificate_refused' => 'The IMAP server\'s certificate is not valid for its name.',
        'tls_unavailable' => 'The IMAP server does not speak TLS on that port. Mailkern imports over TLS only (usually port 993).',
        'address_refused' => 'The host is not on the internet (a local or private address).',
        'source_unavailable' => 'The source could not be reached, time after time. Start again later: the import goes on where it stopped.',
        'incomplete' => 'The import stopped too often before the end. Start again later: it goes on where it stopped.',
        'ledger_damaged' => 'The import\'s record in the mailbox is damaged. Ask the operator before you start again.',
        'too_many_folders' => 'The source has more folders than one import takes.',
        'mailbox_deleted' => 'The mailbox was deleted.',
        'admin_consent_required' => MailServerMicrosoft365Source::CONSENT,
        'mailbox_refused' => 'Microsoft did not open the shared mailbox for the person who signed in. Check its address, and that the person has full access to it (Read and manage) in the Exchange admin centre; new access can take an hour to work. Then start again.',
    ];

    /**
     * #1117: what a state_reason means for an import that included the Online Archive, where it differs. Its sign-in
     * asks User.Read.All, which only an administrator can grant: Microsoft may say so and end the sign-in, or show the
     * person "Need admin approval" and let the code run out, so a declined or expired sign-in names it too.
     */
    public const array ARCHIVE_REASONS = [
        'admin_consent_required' => MailServerMicrosoft365Source::ARCHIVE_CONSENT,
        'sign_in_declined' => 'The sign-in was declined at the source. If Microsoft said "Need admin approval", that is the Online Archive\'s permission (User.Read.All), which only an administrator can grant: ask a Microsoft 365 administrator to grant admin consent for the app, or start again without the Online Archive.',
        'sign_in_expired' => 'The code was not entered in time. If Microsoft said "Need admin approval", that is the Online Archive\'s permission (User.Read.All), which only an administrator can grant: ask a Microsoft 365 administrator to grant admin consent for the app, or start again without the Online Archive.',
    ];

    /** The checkbox on the Microsoft 365 card (#1117), off unless ticked. */
    public const string ARCHIVE_FIELD = 'include_archive';

    /**
     * The contacts' tick on the Microsoft 365 card (#1147 S4), on when the page opens: ticked, the import brings
     * ["mail", "contacts"] and its sign-in asks Contacts.Read too; not ticked, it is an import of the mail alone, sent
     * as before. The mail's tick is always on: an import that leaves the mail out comes later.
     */
    public const string CONTACTS_FIELD = 'include_contacts';

    /** The calendar's tick beside it (#1697 S4), on when the page opens too: ticked, brings has "calendar" and the sign-in asks Calendars.Read. */
    public const string CALENDAR_FIELD = 'include_calendar';

    /** The notes' tick below them (#1697), on when the page opens too: ticked, brings has "notes" and the sign-in asks ShortNotes.Read. */
    public const string NOTES_FIELD = 'include_notes';

    /**
     * The shared mailbox's own form on the Microsoft 365 card (#1855): SHARED_FIELD says it is that form, so an address
     * left empty is refused and never starts an import of the person's own mailbox; it has no ticks, as only mail comes.
     */
    public const string SHARED_FIELD = 'shared';
    public const string SHARED_ADDRESS_FIELD = 'source_mailbox';

    /** Why events were not brought (progress.calendar.reasons), after "<n> left out: "; a name not here is OTHER_REASON. */
    public const array CALENDAR_REASONS = [
        'full' => 'the calendar here is full',
        'elsewhere' => 'already in another calendar of this mailbox',
        'too_large' => 'larger than a calendar here keeps',
        'too_many_attendees' => 'more attendees than a meeting here may have',
        'not_given' => 'Microsoft did not give it this time (a catch-up tries again)',
        'refused' => 'Microsoft refused to give it',
    ];
    private const string OTHER_REASON = 'could not be converted';

    /** What events that did come over lost (progress.calendar.lost): one, and more than one. A name not here is OTHER_LOSS. */
    public const array CALENDAR_LOSSES = [
        'recurrence_pattern' => ['series repeats in a way that could not be converted: only its first event is here', 'series repeat in a way that could not be converted: only their first event is here'],
        'exception' => ['changed event of a series could not be converted and is not here', 'changed events of a series could not be converted and are not here'],
        'cancelled_occurrence' => ['cancelled event of a series could not be read and still shows', 'cancelled events of a series could not be read and still show'],
        'attachments' => ['attachment was not brought (the event says so)', 'attachments were not brought (their events say so)'],
        'time_zone' => ['time zone could not be matched: the times are right, but a series can shift by an hour when the clocks change', 'time zones could not be matched: the times are right, but a series can shift by an hour when the clocks change'],
        'description_cut' => ['description was too long and was cut', 'descriptions were too long and were cut'],
    ];
    private const array OTHER_LOSS = ['other detail was not kept', 'other details were not kept'];

    /** The source's calendars that were not read (progress.calendar.skipped_calendars). */
    public const array CALENDARS_SKIPPED = [
        'shared' => ['calendar that someone else shares was not brought', 'calendars that others share were not brought'],
        'no_room' => ['calendar did not fit: a mailbox here holds a limited number', 'calendars did not fit: a mailbox here holds a limited number'],
    ];
    private const array OTHER_SKIPPED = ['calendar was not brought', 'calendars were not brought'];

    /** The same words for the notes (progress.notes): why they were not brought, what others lost, the mail folders left out. */
    public const array NOTE_REASONS = [
        'full' => 'the Notes folder here is full',
        'too_large' => 'larger than a note here can be',
    ];
    public const array NOTE_LOSSES = [
        'attachments' => ['picture or attachment was not brought', 'pictures or attachments were not brought'],
        'categories' => ['category could not be kept', 'categories could not be kept'],
    ];
    public const array NOTE_FOLDERS_SKIPPED = [
        'notes' => ['mail folder called Notes was left out of the mail, so no note comes twice (if it holds ordinary mail, import again without Notes)', 'mail folders called Notes were left out of the mail, so no note comes twice (if they hold ordinary mail, import again without Notes)'],
    ];
    private const array OTHER_FOLDER = ['mail folder was left out of the mail', 'mail folders were left out of the mail'];

    /** The states an import has not ended in (MailboxImport::LIVE). */
    private const array LIVE = ['waiting_for_sign_in', 'queued', 'running', 'paused'];

    /** Seconds between the page's own reloads while an import is waiting, queued or running. */
    public const int REFRESH_SECONDS = 10;
    public const int HISTORY = 20;
    private const int IMAP_PORT = 993;

    public function __construct(private readonly ResourcePages $mailboxes, private readonly Pages $pages)
    {
    }

    /** @return list<array{0: string, 1: string, 2: string}> */
    public function routes(): array
    {
        $base = $this->mailboxes->definition()->routeBase . '/{mailbox}/import';
        return [
            ['GET', $base, 'show'],
            ['POST', $base, 'start'],
            ['POST', "$base/{import}/pause", 'pause'],
            ['POST', "$base/{import}/resume", 'resume'],
            ['GET', "$base/{import}/cancel", 'cancelModal'],
            ['POST', "$base/{import}/cancel", 'cancel'],
        ];
    }

    /**
     * The page. ?catch_up=<import> fills the IMAP form with the account of that ended import.
     *
     * @param array<string, string> $params
     * @param array<string, mixed> $extra
     */
    public function show(Request $r, array $params, UiContext $ctx, array $extra = []): Response
    {
        $ids = ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']];
        $mailbox = $ctx->call('mailboxes.get', $ids);
        if (!$mailbox->ok()) {
            return $this->pages->failure($ctx, $mailbox);
        }
        $list = $ctx->call('mailbox_imports.list', $ids, ['limit' => self::HISTORY]);
        if (!$list->ok()) {
            return $this->pages->failure($ctx, $list);
        }
        $imports = array_map(static fn (array $i): array => $i + ['reason_text' => self::reasonText($i), 'calendar_notes' => self::calendarNotes($i), 'note_remarks' => self::noteRemarks($i)], $list->body['data'] ?? []);
        // A mailbox has at most one import that has not ended (the API's rule): that one, else the newest for its report
        $current = null;
        foreach ($imports as $i) {
            $current ??= in_array($i['state'], self::LIVE, true) ? $i : null;
        }
        $last = $current === null ? $imports[0] ?? null : null;
        $form = ['source' => 'microsoft_365', 'host' => '', 'port' => '', 'username' => '', 'source_mailbox' => '', 'include_archive' => false, 'include_contacts' => true, 'include_calendar' => true, 'include_notes' => true];
        $catchUp = null;
        $wanted = (string) ($r->query['catch_up'] ?? '');
        foreach ($current === null && $wanted !== '' ? $imports : [] as $i) {
            if ($i['id'] === $wanted && $i['source'] === 'imap') {
                $catchUp = $i;
                $form = ['source' => 'imap'] + self::imapAccount((string) ($i['source_account'] ?? ''));
            }
        }
        $at = $this->mailboxAt($params);
        $live = $current !== null && in_array($current['state'], ['waiting_for_sign_in', 'queued', 'running'], true);
        return $this->pages->page($ctx, 'mailboxes/import.twig', $extra + [
            'title' => 'Import mail into ' . $mailbox->body['address'],
            'mailbox' => $mailbox->body,
            'imports' => $imports,
            'current' => $current,
            'last' => $last,
            'catch_up' => $catchUp,
            'form' => $form,
            'errors' => [],
            'refresh' => $live ? self::REFRESH_SECONDS : null,
            'source_labels' => self::SOURCE_LABELS,
            'state_labels' => self::STATE_LABELS,
            'reasons' => self::REASONS,
            'base' => $this->mailboxes->definition()->basePath($params),
            'sources_href' => '/tenants/' . rawurlencode($params['tenant']) . '/import-sources',
            'mailbox_at' => $at,
            'at' => "$at/import",
            'can_write' => $ctx->can(Scope::MAILBOX_IMPORTS_WRITE, $params['tenant']) && $mailbox->body['deleted_at'] === null,
            'parent' => $this->pages->tenantContext($ctx, $params['tenant'], 'mailboxes'),
            'active_nav' => Pages::tenantNav($ctx, $params['tenant']),
        ], $extra['status'] ?? 200);
    }

    /**
     * Start an import (or catch up: the same thing, the ledger keeps out what came over already). A refusal is said on
     * the form, what was typed kept but the password.
     *
     * @param array<string, string> $params
     */
    public function start(Request $r, array $params, UiContext $ctx): Response
    {
        $source = $r->formString('source');
        $body = ['source' => $source];
        if ($source === 'microsoft_365' && $r->formString(self::ARCHIVE_FIELD) === '1') {
            $body['include_archive'] = true; // #1117: only when ticked; an import without it is sent as before
        }
        $contacts = $source === 'microsoft_365' && $r->formString(self::CONTACTS_FIELD) === '1';
        $calendar = $source === 'microsoft_365' && $r->formString(self::CALENDAR_FIELD) === '1';
        $notes = $source === 'microsoft_365' && $r->formString(self::NOTES_FIELD) === '1';
        if ($contacts || $calendar || $notes) {
            // #1147 S4, #1697 S4: only what is ticked; the mail alone is sent as before
            $body['brings'] = ['mail', ...($contacts ? ['contacts'] : []), ...($calendar ? ['calendar'] : []), ...($notes ? ['notes'] : [])];
        }
        $shared = $source === 'microsoft_365' && $r->formString(self::SHARED_FIELD) === '1';
        if ($shared) {
            $body['source_mailbox'] = trim($r->formString(self::SHARED_ADDRESS_FIELD)); // #1855: empty is refused by the API
        }
        $ticks = $source === 'microsoft_365' && !$shared; // the form that has them; after any other they are as the page opens
        $form = ['source' => $source, 'host' => trim($r->formString('host')), 'port' => trim($r->formString('port')), 'username' => trim($r->formString('username')),
            'source_mailbox' => $body['source_mailbox'] ?? '',
            'include_archive' => isset($body['include_archive']), 'include_contacts' => !$ticks || $contacts, 'include_calendar' => !$ticks || $calendar,
            'include_notes' => !$ticks || $notes];
        if ($source === 'imap') {
            $imap = ['host' => $form['host'], 'username' => $form['username'], 'password' => $r->formString('password')];
            if ($form['port'] !== '') {
                // A port that is not a number goes as text, so the API's own message names it.
                $imap['port'] = ctype_digit($form['port']) && strlen($form['port']) <= 5 ? (int) $form['port'] : $form['port'];
                // A person who types another port than 993 asks for it (#1054); the API's limit and its one answer
                // for a failure on another port still hold.
                if (is_int($imap['port']) && $imap['port'] !== self::IMAP_PORT) {
                    $imap['allow_any_port'] = true;
                }
            }
            $body['imap'] = $imap;
        }
        $result = $ctx->call('mailbox_imports.create', ['tenant' => $params['tenant'], 'mailbox' => $params['mailbox']], [], $body);
        if (!$result->ok() && !in_array($result->status, [409, 422, 429, 503], true)) {
            return $this->pages->failure($ctx, $result);
        }
        if (!$result->ok()) {
            $get = new Request('GET', $r->path, $r->requestId, $r->headers);
            // No refresh: this page is the answer to a POST, and its refusal stays until the person moves on.
            return $this->show($get, $params, $ctx, ['form' => $form, 'errors' => self::errors($result), 'status' => $result->status, 'refresh' => null]);
        }
        $this->pages->notify($ctx, 'ok', $result->body['state'] === 'waiting_for_sign_in'
            ? 'Import started. Enter the code below at Microsoft to let Mailkern read the mailbox.'
            : 'Import started: the login worked, and the mail server begins within a minute.');
        return Response::redirect($this->at($params));
    }

    /** @param array<string, string> $params */
    public function pause(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->change($params, $ctx, 'mailbox_imports.pause', 'Import paused. Nothing more comes over until you resume it; what came over stays.');
    }

    /** @param array<string, string> $params */
    public function resume(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->change($params, $ctx, 'mailbox_imports.resume', 'Import resumed: it goes on where it stopped, within a minute.');
    }

    /**
     * Cancel, from its modal: says what happens before it does.
     *
     * @param array<string, string> $params
     */
    public function cancelModal(Request $r, array $params, UiContext $ctx): Response
    {
        $import = $ctx->call('mailbox_imports.get', $params);
        $live = $import->ok() && in_array($import->body['state'], self::LIVE, true);
        return $this->pages->fragment($ctx, 'modals/mailbox_import_cancel.twig', [
            'import' => $live ? $import->body : null,
            'source_labels' => self::SOURCE_LABELS,
            'error' => $live ? null : ($import->ok() ? 'This import has ended already.' : (string) ($import->body['detail'] ?? 'This import is not there any more.')),
            'action' => $this->at($params) . '/' . rawurlencode($params['import']) . '/cancel',
        ]);
    }

    /** @param array<string, string> $params */
    public function cancel(Request $r, array $params, UiContext $ctx): Response
    {
        return $this->change($params, $ctx, 'mailbox_imports.cancel', 'Import cancelled, and its sign-in dropped. What came over stays in the mailbox; nothing was deleted at the source.');
    }

    /** @param array<string, string> $params */
    private function change(array $params, UiContext $ctx, string $operation, string $done): Response
    {
        $result = $ctx->call($operation, $params);
        $this->pages->notify($ctx, $result->ok() ? 'ok' : 'error', $result->ok() ? $done : (string) ($result->body['detail'] ?? 'That did not work.'));
        return Response::redirect($this->at($params));
    }

    /**
     * The API's refusal by form field: host, port, username, password, source_mailbox, or '' for the whole form (a source not
     * available here, an import already under way).
     *
     * @return array<string, string>
     */
    private static function errors(ApiResult $result): array
    {
        $all = FormInput::errors($result);
        $errors = [];
        foreach ($all as $field => $message) {
            // /imap/host comes as both "imap" and "host": the field's own is the one shown
            if (in_array($field, ['host', 'port', 'username', 'password', 'source', 'source_mailbox'], true)) {
                $errors[$field] = $message;
            }
        }
        return $errors === [] ? ['' => (string) reset($all)] : $errors;
    }

    /**
     * What an import's state_reason means for the person on the page: the Online Archive's own words for an import
     * that included it (#1117), else the usual ones; null without a reason.
     *
     * @param array<string, mixed> $import
     */
    public static function reasonText(array $import): ?string
    {
        $reason = $import['state_reason'] ?? null;
        if (!is_string($reason)) {
            return null;
        }
        if (($import['include_archive'] ?? false) === true && isset(self::ARCHIVE_REASONS[$reason])) {
            return self::ARCHIVE_REASONS[$reason];
        }
        return self::REASONS[$reason] ?? $reason;
    }

    /**
     * What of an import's calendars did not come over as it was, a line each: the events left out and why, what the
     * others lost, and the calendars not brought (#1697 S4). None for an import without the calendars.
     *
     * @param array<string, mixed> $import
     * @return list<string>
     */
    public static function calendarNotes(array $import): array
    {
        return self::remarks($import['progress']['calendar'] ?? null, ['event', 'events'], self::CALENDAR_REASONS, [
            ['lost', self::CALENDAR_LOSSES, self::OTHER_LOSS],
            ['skipped_calendars', self::CALENDARS_SKIPPED, self::OTHER_SKIPPED],
        ]);
    }

    /**
     * The same for an import's notes: those left out and why, what the others lost, and the mail folder left out.
     *
     * @param array<string, mixed> $import
     * @return list<string>
     */
    public static function noteRemarks(array $import): array
    {
        return self::remarks($import['progress']['notes'] ?? null, ['note', 'notes'], self::NOTE_REASONS, [
            ['lost', self::NOTE_LOSSES, self::OTHER_LOSS],
            ['skipped_folders', self::NOTE_FOLDERS_SKIPPED, self::OTHER_FOLDER],
        ]);
    }

    /**
     * A kind's counts by name as lines: the reasons, those with the same words added up, then each of $parts.
     *
     * @param array{string, string} $what one of the kind, and more than one
     * @param array<string, string> $reasons
     * @param list<array{string, array<string, array{string, string}>, array{string, string}}> $parts the counts' key, its words by name, and those for any other name
     * @return list<string>
     */
    private static function remarks(mixed $c, array $what, array $reasons, array $parts): array
    {
        if (!is_array($c)) {
            return [];
        }
        $left = [];
        foreach ((array) ($c['reasons'] ?? []) as $name => $n) {
            $why = $reasons[$name] ?? self::OTHER_REASON;
            $left[$why] = ($left[$why] ?? 0) + (int) $n;
        }
        $lines = [];
        foreach ($left as $why => $n) {
            $lines[] = number_format($n) . ' ' . $what[$n === 1 ? 0 : 1] . " left out: $why";
        }
        foreach ($parts as [$part, $words, $other]) {
            foreach ((array) ($c[$part] ?? []) as $name => $n) {
                $lines[] = number_format((int) $n) . ' ' . ($words[$name] ?? $other)[(int) $n === 1 ? 0 : 1];
            }
        }
        return $lines;
    }

    /**
     * The host, port and user name of an IMAP import's account, "<host>[:<port>]/<user name>".
     *
     * @return array{host: string, port: string, username: string}
     */
    public static function imapAccount(string $account): array
    {
        [$server, $username] = str_contains($account, '/') ? explode('/', $account, 2) : [$account, ''];
        [$host, $port] = preg_match('/^(.+):(\d{1,5})$/', $server, $m) === 1 ? [$m[1], $m[2]] : [$server, ''];
        return ['host' => $host, 'port' => $port === (string) self::IMAP_PORT ? '' : $port, 'username' => $username];
    }

    /** @param array<string, string> $params */
    private function mailboxAt(array $params): string
    {
        return $this->mailboxes->definition()->basePath($params) . '/' . rawurlencode($params['mailbox']);
    }

    /** @param array<string, string> $params */
    private function at(array $params): string
    {
        return $this->mailboxAt($params) . '/import';
    }
}
