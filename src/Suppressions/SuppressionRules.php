<?php

declare(strict_types=1);

namespace Mailkern\Suppressions;

use Mailkern\Kernel\Fields;
use Mailkern\Shared\Email;

/**
 * Validation of suppression input:
 *
 * - email (create only, fixed afterwards): an e-mail address, stored canonical (trimmed, lower case, the
 *   domain in its ASCII form) and at most 254 characters.
 * - reason: one of Suppression::REASONS; manual when left out on create.
 * - note: free text up to 500 characters, no control characters; empty when left out on create.
 * - import: csv (the file's text, at most 2 MB), with a reason and a note for rows that name none.
 *
 * The source is never taken from the caller: Mailkern sets it (manual, import or feedback).
 */
final class SuppressionRules
{
    public const int NOTE_MAX = 500;
    public const int CSV_MAX_BYTES = 2_000_000;

    /**
     * @param array<string, mixed> $input
     * @return array{email: string, reason: string, note: string}
     */
    public static function forCreate(array $input): array
    {
        $f = (new Fields($input))->only(['email', 'reason', 'note']);
        self::email($f, $input);
        $f->enum('reason', 'Reason', Suppression::REASONS, false);
        $f->text('note', 'Note', 0, self::NOTE_MAX, false);
        $clean = $f->done();
        /** @var array{email: string, reason: string, note: string} */
        return ['email' => $clean['email'], 'reason' => $clean['reason'] ?? 'manual', 'note' => $clean['note'] ?? ''];
    }

    /**
     * @param array<string, mixed> $input
     * @return array{reason?: string, note?: string}
     */
    public static function forUpdate(array $input): array
    {
        $f = new Fields($input);
        if (array_key_exists('email', $input)) {
            $f->error('email', 'read_only', 'The address cannot be changed. Suppress the other address and release this one.');
            unset($input['email']);
        }
        $f->only(['reason', 'note', 'email']);
        $f->enum('reason', 'Reason', Suppression::REASONS, false);
        $f->text('note', 'Note', 0, self::NOTE_MAX, false);
        /** @var array{reason?: string, note?: string} */
        return $f->done();
    }

    /**
     * @param array<string, mixed> $input
     * @return array{csv: string, reason: string, note: string}
     */
    public static function forImport(array $input): array
    {
        $f = (new Fields($input))->only(['csv', 'reason', 'note']);
        if (!array_key_exists('csv', $input) || $input['csv'] === '' || $input['csv'] === null) {
            $f->error('csv', 'required', 'Paste the CSV text or choose a CSV file.');
        } elseif (!is_string($input['csv'])) {
            $f->error('csv', 'type', 'The CSV must be text.');
        } elseif (strlen($input['csv']) > self::CSV_MAX_BYTES) {
            $f->error('csv', 'max_length', 'The CSV can be at most 2 MB. Split the file and import the parts one after another.');
        } elseif (!mb_check_encoding($input['csv'], 'UTF-8')) {
            $f->error('csv', 'format', 'The CSV must be UTF-8 text. Save the file as "CSV UTF-8" and try again.');
        } else {
            $f->accept('csv', $input['csv']);
        }
        $f->enum('reason', 'Reason', Suppression::REASONS, false);
        $f->text('note', 'Note', 0, self::NOTE_MAX, false);
        $clean = $f->done();
        /** @var array{csv: string, reason: string, note: string} */
        return ['csv' => $clean['csv'], 'reason' => $clean['reason'] ?? 'manual', 'note' => $clean['note'] ?? ''];
    }

    /** The address as Mailkern stores and hashes it, or null when it is not one. */
    public static function canonicalEmail(string $value): ?string
    {
        $email = Email::canonical($value);
        return $email === null || strlen($email) > 254 ? null : $email;
    }

    /** @param array<string, mixed> $input */
    private static function email(Fields $f, array $input): void
    {
        if (!array_key_exists('email', $input) || $input['email'] === '' || $input['email'] === null) {
            $f->error('email', 'required', 'E-mail address is required.');
            return;
        }
        if (!is_string($input['email'])) {
            $f->error('email', 'type', 'E-mail address must be text.');
            return;
        }
        $email = self::canonicalEmail($input['email']);
        if ($email === null) {
            $f->error('email', 'format', 'E-mail address must be a valid address like name@example.com.');
            return;
        }
        $f->accept('email', $email);
    }
}
