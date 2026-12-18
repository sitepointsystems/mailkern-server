<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;

/**
 * Importing a calendar file (.ics, iCalendar) or a contacts file (.vcf, vCard 3.0 or 4.0) into a mailbox (M8.6,
 * work item #471; docs/MAILSERVER.md section 7), as calendar and contact programs export them: into one of its
 * calendars or address books, the default one, or a new one. mk-mail cuts the file into objects and stores each with
 * the checks a calendar or contacts program's own write gets; it sends nothing (an imported meeting invites nobody
 * and answers no one). A second import of the same file adds nothing: an object whose UID is there already is left
 * as it is, or written over with on_conflict "replace".
 *
 * The scope is mailbox_imports:write, the mail import's: the tenant's owners only, a key only when named. Each
 * import is in the audit log with its counts, never with the file's content.
 */
final class PimImportService
{
    /** The largest file: the upload limit (Request::MAX_FILE_BYTES) and mk-mail's (pimimport.MaxFileBytes). */
    public const int MAX_FILE_BYTES = 10 * 1024 * 1024;
    /** The longest name of a new calendar or address book, in bytes as mk-mail counts them. */
    public const int MAX_NAME_BYTES = 200;

    /** The reasons an object is not imported, as mk-mail and the API say them. */
    public const array REASONS = [
        'invalid', 'unsupported', 'too_large', 'too_many_attendees', 'full', 'elsewhere', 'version_2_1',
    ];

    public function __construct(
        private readonly MailboxDataAccess $access,
        private readonly AuditLog $audit,
    ) {
    }

    /**
     * Imports an iCalendar file into one of the mailbox's calendars.
     *
     * @return array<string, mixed>
     */
    public function importCalendar(Actor $actor, string $tenant, string $mailbox, mixed $body): array
    {
        return $this->import($actor, $tenant, $mailbox, $body, 'calendar');
    }

    /**
     * Imports a vCard file into one of the mailbox's address books.
     *
     * @return array<string, mixed>
     */
    public function importContacts(Actor $actor, string $tenant, string $mailbox, mixed $body): array
    {
        return $this->import($actor, $tenant, $mailbox, $body, 'address_book');
    }

    /**
     * @param 'calendar'|'address_book' $what
     * @return array<string, mixed>
     */
    private function import(Actor $actor, string $tenant, string $mailbox, mixed $body, string $what): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::MAILBOX_IMPORTS_WRITE);
        $calendar = $what === 'calendar';
        $target = $calendar ? 'calendar' : 'address_book';
        $newField = $calendar ? 'new_calendar' : 'new_address_book';
        $label = $calendar ? 'calendar' : 'address book';
        if (!is_array($body)) {
            throw Failure::field('', 'type', 'The body is an object: {"data": "<the file\'s text>"}.');
        }
        $errors = [];
        foreach (array_keys($body) as $k) {
            if (!in_array($k, ['data', $target, $newField, 'name', 'on_conflict'], true)) {
                $errors[] = ['pointer' => '/' . $k, 'code' => 'unknown_field', 'message' => "There is no field \"$k\"."];
            }
        }
        $data = $body['data'] ?? null;
        if (!is_string($data) || $data === '') {
            $errors[] = ['pointer' => '/data', 'code' => 'required', 'message' => 'data is the text of the ' . ($calendar ? '.ics' : '.vcf') . ' file.'];
        } elseif (strlen($data) > self::MAX_FILE_BYTES) {
            $errors[] = ['pointer' => '/data', 'code' => 'too_large', 'message' => 'The file is larger than 10 MiB. Split it, or export a shorter time span.'];
        } elseif (!mb_check_encoding($data, 'UTF-8')) {
            $errors[] = ['pointer' => '/data', 'code' => 'encoding', 'message' => 'The file is not UTF-8. Export it again as UTF-8.'];
        }
        $into = $body[$target] ?? null;
        if ($into !== null && (!is_string($into) || preg_match(CalendarService::CALENDAR_ID, $into) !== 1)) {
            $errors[] = ['pointer' => '/' . $target, 'code' => 'format', 'message' => "$target is the id of one of the mailbox's {$label}s."];
        }
        $new = $body[$newField] ?? false;
        if (!is_bool($new)) {
            $errors[] = ['pointer' => '/' . $newField, 'code' => 'type', 'message' => "$newField is true or false."];
        } elseif ($new && $into !== null) {
            $errors[] = ['pointer' => '/' . $newField, 'code' => 'conflict', 'message' => "Give $target or $newField, not both."];
        }
        $name = $body['name'] ?? null;
        if ($name !== null) {
            if (!is_string($name) || trim($name) === '' || strlen($name) > self::MAX_NAME_BYTES || !mb_check_encoding($name, 'UTF-8') || preg_match('/[\x00-\x1f\x7f]/', $name) === 1) {
                $errors[] = ['pointer' => '/name', 'code' => 'format', 'message' => 'name is a text of at most ' . self::MAX_NAME_BYTES . ' bytes, without line breaks.'];
            } elseif ($new !== true) {
                $errors[] = ['pointer' => '/name', 'code' => 'conflict', 'message' => "name names a new $label: give it with $newField true."];
            }
        }
        $conflict = $body['on_conflict'] ?? 'skip';
        if (!in_array($conflict, ['skip', 'replace'], true)) {
            $errors[] = ['pointer' => '/on_conflict', 'code' => 'enum', 'message' => 'on_conflict is skip (keep what is there) or replace.'];
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        /** @var string $data */
        /** @var ?string $into */
        /** @var ?string $name */
        if ($o['mailbox']['kind'] !== 'user') {
            throw Failure::conflict('shared_mailbox', "A shared mailbox has no {$label}s of its own: nobody logs in to it to read them. Import into a member's mailbox.");
        }
        if ($o['mailbox']['deleted_at'] !== null) {
            throw Failure::conflict('mailbox_deleted', "The mailbox is deleted. Restore it before importing into it.");
        }
        $request = ['data' => base64_encode($data), 'replace' => $conflict === 'replace'];
        if ($calendar) {
            $request['address'] = $o['mailbox']['address'];
        }
        if ($into !== null) {
            $request['into'] = $into;
        }
        if ($new === true) {
            $request['new'] = true;
            if ($name !== null) {
                $request['name'] = trim($name);
            }
        }
        $result = $this->access->ask($calendar ? 'calendars/import' : 'contacts/import', $o['mailbox'], $request);
        $code = is_string($result['body']['error'] ?? null) ? $result['body']['error'] : '';
        if ($result['status'] !== 200) {
            throw match (true) {
                $result['status'] === 422 && $code === 'invalid_file' => Failure::validation([[
                    'pointer' => '/data', 'code' => 'invalid_file',
                    'message' => 'The file cannot be read as ' . ($calendar ? 'an iCalendar' : 'a vCard') . ' file'
                        . (is_int($result['body']['line'] ?? null) && $result['body']['line'] > 0 ? ' (line ' . $result['body']['line'] . ')' : '')
                        . ': ' . MailboxDataAccess::text($result['body']['reason'] ?? null, 200) . '. Nothing was imported.',
                ]]),
                $result['status'] === 404 => Failure::notFound($label),
                $code === 'too_many_calendars', $code === 'too_many_address_books' => Failure::conflict($code, "The mailbox has as many {$label}s as it may. Import into one it has."),
                $code === 'invalid_name' => Failure::field('/name', 'format', 'The mail server would not take that name.'),
                default => Failure::unavailable('mail_server_error', 'The mail server could not import the file now. Try again later.'),
            };
        }
        $out = self::toApi($result['body'], $what, $o['mailbox']['public_id'], $conflict);
        $this->audit->record($actor, $o['tenant']->id, $calendar ? 'mailbox.calendar_imported' : 'mailbox.contacts_imported', 'mailbox', $o['mailbox']['public_id'], [
            $target . '_id' => $out[$target . '_id'], $target . '_created' => $out[$target . '_created'],
            'bytes' => strlen($data), 'on_conflict' => $conflict,
            'objects' => $out['objects'], 'created' => $out['created'], 'replaced' => $out['replaced'],
            'unchanged' => $out['unchanged'], 'existing' => $out['existing'], 'not_imported' => $out['not_imported'],
        ]);
        return $out;
    }

    /**
     * mk-mail's answer as the API gives it.
     *
     * @param array<string, mixed> $b
     * @param 'calendar'|'address_book' $what
     * @return array<string, mixed>
     */
    private static function toApi(array $b, string $what, string $mailboxId, string $conflict): array
    {
        $into = is_array($b['into'] ?? null) ? $b['into'] : [];
        $id = is_string($into['id'] ?? null) && preg_match(CalendarService::CALENDAR_ID, $into['id']) === 1 ? $into['id'] : null;
        $counts = is_array($b['counts'] ?? null) ? $b['counts'] : [];
        $count = static fn (string $k): int => is_int($counts[$k] ?? null) && $counts[$k] >= 0 ? $counts[$k] : 0;
        $reasons = [];
        foreach (self::REASONS as $r) {
            if ($count($r) > 0) {
                $reasons[$r] = $count($r);
            }
        }
        $problems = [];
        foreach (is_array($b['problems'] ?? null) ? array_slice($b['problems'], 0, 100) : [] as $p) {
            if (is_array($p) && is_int($p['position'] ?? null) && is_string($p['reason'] ?? null) && in_array($p['reason'], self::REASONS, true)) {
                $problems[] = [
                    'position' => $p['position'],
                    'line' => is_int($p['line'] ?? null) ? $p['line'] : null,
                    'type' => is_string($p['type'] ?? null) && preg_match('/^[a-z0-9-]{1,64}$/', $p['type']) === 1 ? $p['type'] : null,
                    'reason' => $p['reason'],
                ];
            }
        }
        $objects = is_int($b['objects'] ?? null) && $b['objects'] >= 0 ? $b['objects'] : 0;
        $done = $count('created') + $count('replaced') + $count('unchanged') + $count('existing');
        $out = [
            'object' => $what === 'calendar' ? 'calendar_import' : 'contact_import',
            'mailbox_id' => $mailboxId,
            $what . '_id' => $id,
            $what . '_created' => ($into['created'] ?? false) === true,
            $what . '_name' => is_string($into['display_name'] ?? null) && $into['display_name'] !== '' ? MailboxDataAccess::text($into['display_name'], 200) : null,
            'on_conflict' => $conflict,
            'objects' => $objects,
            'created' => $count('created'),
            'replaced' => $count('replaced'),
            'unchanged' => $count('unchanged'),
            'existing' => $count('existing'),
            'not_imported' => max(0, $objects - $done),
            'reasons' => (object) $reasons,
            'problems' => $problems,
        ];
        if ($what === 'calendar') {
            $out['timezones'] = is_int($b['timezones'] ?? null) && $b['timezones'] >= 0 ? $b['timezones'] : 0;
        }
        return $out;
    }
}
