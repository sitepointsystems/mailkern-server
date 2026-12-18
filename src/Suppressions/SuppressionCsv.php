<?php

declare(strict_types=1);

namespace Mailkern\Suppressions;

use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Time;

/**
 * A tenant's suppression list as CSV, both ways.
 *
 * Import reads what other providers and spreadsheets export:
 * - With a header row, the columns named email (or e-mail, email_address, address), reason and note are
 *   read, in any order, and other columns are ignored. Without one, the first column is the address and
 *   the rest of the row is ignored.
 * - Commas or semicolons (the delimiter of the header, or of the first row; a row with none of that one but the
 *   other is read with the other); quoted cells; a UTF-8 byte order mark; Windows line ends. Blank lines are skipped.
 * - A row with an address that is not valid, a reason Mailkern does not know, or an address that came
 *   earlier in the file is skipped and reported with its line number. The rest is imported.
 * - At most 10,000 rows per import.
 *
 * Export writes email, reason, source, note, created_at, deleted_at. A cell that a spreadsheet would run as
 * a formula (it starts with =, +, - or @) gets a leading apostrophe, which import takes off again.
 */
final class SuppressionCsv
{
    public const int MAX_ROWS = 10_000;
    public const array EXPORT_COLUMNS = ['email', 'reason', 'source', 'note', 'created_at', 'deleted_at'];
    private const array EMAIL_HEADERS = ['email', 'e-mail', 'email_address', 'email address', 'address'];

    /**
     * @return array{rows: list<array{line: int, email: string, reason: string, note: string}>, skipped: list<array{line: int, value: string, code: string, message: string}>, total: int}
     */
    public static function parse(string $csv, string $defaultReason, string $defaultNote): array
    {
        $csv = str_starts_with($csv, "\u{FEFF}") ? substr($csv, 3) : $csv;
        $lines = self::records($csv);
        $first = null;
        foreach ($lines as $record) {
            if (trim($record['text']) !== '') {
                $first = $record['text'];
                break;
            }
        }
        if ($first === null) {
            throw Failure::field('/csv', 'empty', 'The CSV has no rows.');
        }
        $delimiter = substr_count($first, ';') > substr_count($first, ',') ? ';' : ',';
        $columns = ['email' => 0, 'reason' => null, 'note' => null];
        $header = false;
        $cells = array_map(static fn ($c): string => strtolower(trim((string) $c)), str_getcsv($first, $delimiter, '"', ''));
        foreach ($cells as $i => $cell) {
            if (in_array($cell, self::EMAIL_HEADERS, true)) {
                $columns['email'] = $i;
                $header = true;
            }
        }
        if ($header) {
            foreach ($cells as $i => $cell) {
                if ($cell === 'reason') {
                    $columns['reason'] = $i;
                }
                if ($cell === 'note' || $cell === 'notes') {
                    $columns['note'] = $i;
                }
            }
        }

        $rows = [];
        $skipped = [];
        $seen = [];
        $total = 0;
        $headerSkipped = false;
        foreach ($lines as $record) {
            if (trim($record['text']) === '') {
                continue;
            }
            if ($header && !$headerSkipped) {
                $headerSkipped = true;
                continue;
            }
            $total++;
            if ($total > self::MAX_ROWS) {
                throw Failure::field('/csv', 'too_many_rows', 'The CSV has more than 10,000 rows. Split the file and import the parts one after another.');
            }
            $line = $record['line'];
            $row = str_getcsv($record['text'], $delimiter, '"', '');
            $other = $delimiter === ',' ? ';' : ',';
            if (count($row) === 1 && str_contains($record['text'], $other)) {
                // A row in the other delimiter than the header's (a file edited by hand, QA "looked odd" list): read
                // it with that one, as the help promises commas or semicolons.
                $row = str_getcsv($record['text'], $other, '"', '');
            }
            $raw =self::unguard(trim((string) ($row[$columns['email']] ?? '')));
            $email = SuppressionRules::canonicalEmail($raw);
            if ($email === null) {
                $skipped[] = ['line' => $line, 'value' => mb_substr($raw, 0, 254), 'code' => $raw === '' ? 'missing_email' : 'invalid_email', 'message' => $raw === '' ? 'No address in this row.' : 'Not a valid e-mail address.'];
                continue;
            }
            $reason = $defaultReason;
            if ($columns['reason'] !== null && trim((string) ($row[$columns['reason']] ?? '')) !== '') {
                $reason = self::reason(trim((string) $row[$columns['reason']]));
                if ($reason === null) {
                    $skipped[] = ['line' => $line, 'value' => $email, 'code' => 'invalid_reason', 'message' => 'Unknown reason "' . mb_substr(trim((string) $row[$columns['reason']]), 0, 40) . '". Use one of: ' . implode(', ', Suppression::REASONS) . '.'];
                    continue;
                }
            }
            $note = $defaultNote;
            if ($columns['note'] !== null && trim((string) ($row[$columns['note']] ?? '')) !== '') {
                $note = mb_substr(self::unguard(trim(preg_replace('/[\x00-\x1F\x7F]+/u', ' ', (string) $row[$columns['note']]) ?? '')), 0, SuppressionRules::NOTE_MAX);
            }
            if (isset($seen[$email])) {
                $skipped[] = ['line' => $line, 'value' => $email, 'code' => 'duplicate', 'message' => "The same address is on line {$seen[$email]}."];
                continue;
            }
            $seen[$email] = $line;
            $rows[] = ['line' => $line, 'email' => $email, 'reason' => $reason, 'note' => $note];
        }
        return ['rows' => $rows, 'skipped' => $skipped, 'total' => $total];
    }

    /** @param list<Suppression> $suppressions */
    public static function export(array $suppressions): string
    {
        $out = fopen('php://temp', 'r+') ?: throw new \RuntimeException('No temporary stream.');
        fputcsv($out, self::EXPORT_COLUMNS, ',', '"', '');
        foreach ($suppressions as $s) {
            fputcsv($out, [
                self::guard($s->email ?? ''),
                $s->reason,
                $s->source,
                self::guard($s->note),
                (string) Time::api($s->createdAt),
                (string) Time::api($s->deletedAt),
            ], ',', '"', '');
        }
        rewind($out);
        $csv = (string) stream_get_contents($out);
        fclose($out);
        return $csv;
    }

    /**
     * Physical records with the line each starts on; a quoted cell may span lines.
     *
     * @return list<array{line: int, text: string}>
     */
    private static function records(string $csv): array
    {
        $csv = str_replace(["\r\n", "\r"], "\n", $csv);
        $records = [];
        $buffer = '';
        $start = 1;
        $lineNo = 0;
        foreach (explode("\n", $csv) as $line) {
            $lineNo++;
            if ($buffer === '') {
                $start = $lineNo;
                $buffer = $line;
            } else {
                $buffer .= "\n" . $line;
            }
            if (substr_count($buffer, '"') % 2 === 0) {
                $records[] = ['line' => $start, 'text' => $buffer];
                $buffer = '';
            }
        }
        if ($buffer !== '') {
            $records[] = ['line' => $start, 'text' => $buffer];
        }
        return $records;
    }

    /** A reason from another provider's export, in Mailkern's words; null when unknown. */
    private static function reason(string $value): ?string
    {
        $v = str_replace([' ', '-'], '_', strtolower($value));
        return match ($v) {
            'complained', 'complaint', 'spam', 'spam_complaint' => 'complained',
            'hard_bounced', 'hard_bounce', 'bounce', 'bounced' => 'hard_bounced',
            'soft_bounced', 'soft_bounce', 'soft_bounces' => 'soft_bounced',
            'invalid', 'invalid_address' => 'invalid',
            'unsubscribed', 'unsubscribe' => 'unsubscribed',
            'manual' => 'manual',
            default => null,
        };
    }

    private static function guard(string $cell): string
    {
        return $cell !== '' && in_array($cell[0], ['=', '+', '-', '@'], true) ? "'" . $cell : $cell;
    }

    private static function unguard(string $cell): string
    {
        return strlen($cell) > 1 && $cell[0] === "'" && in_array($cell[1], ['=', '+', '-', '@'], true) ? substr($cell, 1) : $cell;
    }
}
