<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Json;

/**
 * What a mailbox's settings document may hold (work item #2235, the plan "settings sync across the webmail and the
 * apps", its table "What really does not follow"). Only the keys below, each with its own shape, at every level: an
 * unknown key is refused, so nothing else (a password, a token, a linked account) has a place in it. What stays on the
 * device (pane sizes, folded sections, notifications, snoozed reminders, the last view) has no key here.
 *
 * A choice from a fixed set (a palette, a font, a swipe action) is checked as a short word, not against the set: the
 * apps own those sets and read a word they do not know as their default, so a new palette needs no new server.
 *
 * Every part has a limit, and the whole document has MAX_BYTES as stored.
 */
final class MailboxSettingsRules
{
    /** The whole document as JSON: what the column (TEXT) holds. */
    public const int MAX_BYTES = 65_535;
    /** How many faults one refusal names. */
    private const int MAX_ERRORS = 20;

    private const string WORD = '/\A[A-Za-z0-9][A-Za-z0-9-]{0,31}\z/';
    private const string COLOUR = '/\A#[0-9a-f]{6}\z/';

    /** @var list<array{pointer: string, code: string, message: string}> */
    private array $errors = [];

    private function __construct()
    {
    }

    /**
     * Each key and its shape: 'word', 'bool', 'colour', ['int', min, max], ['text', most characters], ['list', most items,
     * shape], ['map', most entries, shape] (keyed by "account id|folder id"), ['object', shape by key].
     *
     * @return array<string, mixed>
     */
    private static function shapes(): array
    {
        $font = ['object', ['family' => 'word', 'size' => ['int', 6, 72]]];
        return [
            'theme' => 'word',
            'palettes' => ['object', ['light' => 'word', 'dark' => 'word']],
            'fonts' => ['object', ['list' => $font, 'reading' => $font, 'compose' => $font]],
            'messageBackground' => ['object', ['mode' => 'word', 'colour' => 'colour']],
            'mailLayout' => ['object', ['readingPane' => 'word', 'density' => 'word', 'groupByDate' => 'bool']],
            'listOrders' => ['map', 200, ['object', ['by' => 'word', 'ascending' => 'bool']]],
            'swipe' => ['object', ['left' => 'word', 'right' => 'word']],
            'readDelayMs' => ['int', 0, 60_000],
            'undoSendMs' => ['int', 0, 60_000],
            'favourites' => ['list', 500, ['text', 255]],
            'sectionOrder' => ['list', 20, 'word'],
            'labelsTitle' => ['text', 40],
            'savedSearches' => ['list', 20, ['object', [
                'id' => ['text', 100],
                'name' => ['text', 255],
                'match' => 'word',
                'conditions' => ['list', 30, ['object', ['field' => 'word', 'value' => ['text', 1_000]]]],
                'folder' => ['text', 255],
            ]]],
            'allInboxes' => ['object', ['show' => 'bool', 'shared' => 'bool']],
            'unreadView' => ['object', ['show' => 'bool', 'markRead' => 'bool']],
            'calendarOptions' => ['object', ['weekNumbers' => 'bool', 'firstDay' => 'word']],
            'senderPaneOptions' => ['object', ['includeSent' => 'bool', 'showAppointments' => 'bool', 'daysBack' => ['int', 0, 3_650], 'daysAhead' => ['int', 0, 3_650]]],
            'remoteImages' => 'word',
            'imageSenders' => ['list', 1_000, ['text', 254]],
            'signatureOptions' => ['object', ['onNew' => 'bool', 'onAnswer' => 'bool', 'position' => 'word']],
        ];
    }

    /** @return list<string> the keys a document may have */
    public static function keys(): array
    {
        return array_keys(self::shapes());
    }

    /**
     * The document as it is stored: JSON with its keys in the order of shapes(), so the same settings are the same
     * text. A key that is left out stays out. Throws a 422 that names what is wrong.
     *
     * @param array<array-key, mixed> $settings the document, decoded with objects as arrays
     */
    public static function clean(array $settings): string
    {
        $rules = new self();
        $json = Json::encode($rules->value('', ['object', self::shapes()], $settings));
        if ($rules->errors !== []) {
            throw Failure::validation($rules->errors);
        }
        if (strlen($json) > self::MAX_BYTES) {
            throw Failure::field('', 'too_large', 'The settings can be at most ' . number_format(self::MAX_BYTES) . ' bytes together; these are ' . number_format(strlen($json)) . '.');
        }
        return $json;
    }

    private function value(string $at, mixed $shape, mixed $value): mixed
    {
        if (count($this->errors) >= self::MAX_ERRORS) {
            return null;
        }
        [$kind, $a, $b] = is_array($shape) ? $shape + [null, null, null] : [$shape, null, null];
        return match ($kind) {
            'word' => is_string($value) && preg_match(self::WORD, $value) === 1 ? $value : $this->refuse($at, 'format', 'This is a word of at most 32 letters, digits and hyphens.'),
            'colour' => is_string($value) && preg_match(self::COLOUR, $value) === 1 ? $value : $this->refuse($at, 'format', 'This is a colour like #aabbcc, in small letters.'),
            'bool' => is_bool($value) ? $value : $this->refuse($at, 'type', 'This is true or false.'),
            'int' => is_int($value) && $value >= $a && $value <= $b ? $value : $this->refuse($at, 'out_of_range', "This is a whole number from $a to $b."),
            'text' => is_string($value) && self::isText($value, $a) ? $value : $this->refuse($at, 'format', "This is text of at most $a characters, without control characters."),
            'list' => $this->items($at, $a, $b, $value),
            'map' => $this->map($at, $a, $b, $value),
            'object' => $this->object($at, $a, $value),
            default => throw new \LogicException("No shape $kind."),
        };
    }

    /** @return list<mixed>|null */
    private function items(string $at, int $most, mixed $shape, mixed $value): ?array
    {
        if (!is_array($value) || !array_is_list($value)) {
            return $this->refuse($at, 'type', 'This is a list.');
        }
        if (count($value) > $most) {
            return $this->refuse($at, 'too_many', "This list has at most $most items.");
        }
        $clean = [];
        foreach ($value as $i => $item) {
            $clean[] = $this->value("$at/$i", $shape, $item);
        }
        return $clean;
    }

    /** Entries by "account id|folder id", in the order they came: the apps keep the latest choice last. */
    private function map(string $at, int $most, mixed $shape, mixed $value): ?\stdClass
    {
        if (!is_array($value)) {
            return $this->refuse($at, 'type', 'This is an object.');
        }
        if (count($value) > $most) {
            return $this->refuse($at, 'too_many', "This object has at most $most entries.");
        }
        $clean = new \stdClass();
        foreach ($value as $key => $item) {
            $key = (string) $key;
            if (!self::isText($key, 511) || !str_contains($key, '|')) {
                $this->refuse("$at/" . self::pointer($key), 'format', 'An entry is named by an account id, "|" and a folder id.');
                continue;
            }
            $clean->{$key} = $this->value("$at/" . self::pointer($key), $shape, $item);
        }
        return $clean;
    }

    /** @param array<string, mixed> $shapes */
    private function object(string $at, array $shapes, mixed $value): ?\stdClass
    {
        if (!is_array($value)) {
            return $this->refuse($at, 'type', 'This is an object.');
        }
        foreach (array_keys(array_diff_key($value, $shapes)) as $unknown) {
            $this->refuse("$at/" . self::pointer((string) $unknown), 'unknown_field', 'This key is not one of the settings.');
        }
        $clean = new \stdClass();
        foreach ($shapes as $key => $shape) {
            if (array_key_exists($key, $value)) {
                $clean->{$key} = $this->value("$at/$key", $shape, $value[$key]);
            }
        }
        return $clean;
    }

    private static function isText(string $value, int $most): bool
    {
        return preg_match('/\A[^\x00-\x1F\x7F]{0,' . $most . '}\z/u', $value) === 1;
    }

    /** A key in a JSON pointer, cut short: it is the caller's own text. */
    private static function pointer(string $key): string
    {
        return str_replace(['~', '/'], ['~0', '~1'], mb_substr(mb_scrub($key), 0, 64));
    }

    private function refuse(string $at, string $code, string $message): null
    {
        if (count($this->errors) < self::MAX_ERRORS) {
            $this->errors[] = ['pointer' => $at, 'code' => $code, 'message' => $message];
        }
        return null;
    }
}
