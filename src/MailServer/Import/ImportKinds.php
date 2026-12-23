<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

use Mailkern\Kernel\Failure;

/**
 * What an import brings (#1147 S4, docs/MAILSERVER.md section 7): the mail always, and from Microsoft 365 the contacts,
 * the calendars and Outlook's sticky notes (#1697) too when the person who starts it ticks them.
 *
 * The kinds are kept in mailbox_imports.brings in a fixed order, comma-separated; NULL is the mail only, which every
 * import from before #1147 S4 is. An import's sign-in asks the permissions of its kinds and no others, and its token's
 * refresh asks exactly those (Microsoft refuses a refresh that asks more than was consented to), so the kinds of an
 * import never change after it is created: another kind is another import, with a sign-in of its own.
 */
final class ImportKinds
{
    public const string MAIL = 'mail';
    public const string CONTACTS = 'contacts';
    public const string CALENDAR = 'calendar';
    public const string NOTES = 'notes';

    /** Every kind, in the order the column keeps them. */
    public const array ALL = [self::MAIL, self::CONTACTS, self::CALENDAR, self::NOTES];

    /** The kinds besides the mail that an import from Microsoft 365 can bring. */
    public const array MICROSOFT_365 = [self::CONTACTS, self::CALENDAR, self::NOTES];

    /** A kind's counts by name (mk-mail's names), each only when there are any; the contacts have none. */
    public const array DETAILS = [
        self::CALENDAR => ['reasons', 'lost', 'skipped_calendars'],
        self::NOTES => ['reasons', 'lost', 'skipped_folders'],
    ];
    /** The most names kept of one of them. */
    private const int MAX_NAMES = 50;

    /** The kinds of a mailbox_imports row: its brings column, NULL the mail only. @return list<string> */
    public static function fromColumn(mixed $column): array
    {
        if (!is_string($column) || $column === '') {
            return [self::MAIL];
        }
        $given = explode(',', $column);
        $kinds = array_values(array_filter(self::ALL, static fn (string $k): bool => in_array($k, $given, true)));
        return in_array(self::MAIL, $kinds, true) ? $kinds : [self::MAIL, ...$kinds];
    }

    /** The column of a list of kinds: NULL for the mail only, so such an import is stored as one from before. @param list<string> $kinds */
    public static function toColumn(array $kinds): ?string
    {
        return $kinds === [self::MAIL] ? null : implode(',', $kinds);
    }

    /**
     * The brings of a create, checked: a list of known kinds without one twice, the mail always in it (an import that
     * leaves the mail out is for a later slice), any other only from Microsoft 365. Absent is the mail only, so a
     * caller from before #1147 S4 gets what it got. The answer is in the fixed order.
     *
     * @return list<string>
     */
    public static function fromInput(mixed $brings, string $source): array
    {
        if ($brings === null) {
            return [self::MAIL];
        }
        if (!is_array($brings) || !array_is_list($brings)) {
            throw Failure::field('/brings', 'type', 'brings is a list of kinds, such as ["mail", "contacts"].');
        }
        foreach ($brings as $i => $kind) {
            if (!is_string($kind) || !in_array($kind, self::ALL, true)) {
                throw Failure::field("/brings/$i", 'invalid', 'A kind is one of: ' . implode(', ', self::ALL) . '.');
            }
            if (array_search($kind, $brings, true) !== $i) {
                throw Failure::field("/brings/$i", 'duplicate', "The kind $kind is named twice.");
            }
            if ($kind !== self::MAIL && ($source !== MailImportSources::MICROSOFT_365 || !in_array($kind, self::MICROSOFT_365, true))) {
                throw Failure::field("/brings/$i", 'not_allowed', "Only an import from Microsoft 365 can bring $kind.");
            }
        }
        if (!in_array(self::MAIL, $brings, true)) {
            throw Failure::field('/brings', 'mail_required', 'An import always brings the mail; leaving it out is not possible yet.');
        }
        return array_values(array_filter(self::ALL, static fn (string $k): bool => in_array($k, $brings, true)));
    }

    /**
     * The counts per kind besides the mail, from the kind_counts column: {"contacts": {"imported": n, "left_out": n}},
     * the calendar's and the notes' with their counts by name. A kind the column does not have yet is 0 and 0; one the import does not
     * bring is left out.
     *
     * @param list<string> $kinds
     * @return array<string, array{imported: int, left_out: int, reasons?: array<string, int>, lost?: array<string, int>, skipped_calendars?: array<string, int>, skipped_folders?: array<string, int>}>
     */
    public static function countsFromColumn(mixed $column, array $kinds): array
    {
        $stored = is_string($column) ? json_decode($column, true) : null;
        $out = [];
        foreach ($kinds as $kind) {
            if ($kind === self::MAIL) {
                continue;
            }
            $c = is_array($stored) && is_array($stored[$kind] ?? null) ? $stored[$kind] : [];
            $out[$kind] = self::counts($kind, $c);
        }
        return $out;
    }

    /**
     * One kind's counts, as the mail server reports them or the column keeps them, cleaned: imported and left_out, and
     * for the calendar and the notes also why some were left out (reasons), what those brought lost (lost) and the
     * source's calendars not brought (skipped_calendars) or mail folders left out (skipped_folders), a count by name each.
     *
     * @param array<string, mixed> $c
     * @return array{imported: int, left_out: int, reasons?: array<string, int>, lost?: array<string, int>, skipped_calendars?: array<string, int>, skipped_folders?: array<string, int>}
     */
    public static function counts(string $kind, array $c): array
    {
        $out = [
            'imported' => is_int($c['imported'] ?? null) ? max(0, $c['imported']) : 0,
            'left_out' => is_int($c['left_out'] ?? null) ? max(0, $c['left_out']) : 0,
        ];
        foreach (self::DETAILS[$kind] ?? [] as $detail) {
            $named = array_filter(is_array($c[$detail] ?? null) ? $c[$detail] : [], static fn (mixed $n, int|string $name): bool
                => is_int($n) && $n > 0 && preg_match('/\A[a-z][a-z_]{0,63}\z/', (string) $name) === 1, ARRAY_FILTER_USE_BOTH);
            ksort($named);
            $out[$detail] = array_slice($named, 0, self::MAX_NAMES);
        }
        return $out;
    }
}
