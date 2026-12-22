<?php

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\ApiResult;

/** Between HTML forms and API bodies: form values to a JSON body, API errors back to form fields. */
final class FormInput
{
    /**
     * @param array<string, mixed> $form
     * @param list<array<string, mixed>> $fields
     */
    public static function toBody(array $form, array $fields, string $mode): \stdClass
    {
        $body = new \stdClass();
        $on = static fn (mixed $raw): bool => $raw === '1' || $raw === 'on';
        foreach ($fields as $field) {
            $name = (string) $field['name'];
            $raw = $form[$name] ?? null;
            if (($field['form_only'] ?? false) === true) {
                // A control of the form only, read by another field (null_unless).
                continue;
            }
            if (($field['omit_blank'] ?? false) === true && (!is_string($raw) || trim($raw) === '')) {
                // Left empty: the API's default applies.
                continue;
            }
            if (isset($field['in'])) {
                // A member of an object field (the tenant's limits.daily_messages): blank is null ("no limit"),
                // a whole number goes as a number, anything else as typed, for the API to name. A checkbox is a
                // boolean, and a text member (the reason of a litigation hold) goes as typed, blank as null.
                $object = $body->{(string) $field['in']} ?? new \stdClass();
                if ($field['type'] === 'checkbox') {
                    $object->{$name} = $on($raw);
                } elseif ($field['type'] === 'text' && ($field['as_text'] ?? false) === true) {
                    $text = is_string($raw) ? trim($raw) : '';
                    $object->{$name} = $text === '' ? null : $text;
                } else {
                    $value = is_string($raw) ? trim(str_replace([',', '_', ' '], '', $raw)) : '';
                    // Up to 18 digits is a number (the storage cap's 1 PiB has 16, #1550); longer goes as typed.
                    $object->{$name} = $value === '' ? null : (ctype_digit($value) && strlen($value) < 19 ? (int) $value : $value);
                }
                $body->{(string) $field['in']} = $object;
                continue;
            }
            switch ($field['type']) {
                case 'checkbox':
                    $body->{$name} = $on($raw);
                    break;
                case 'checkboxes':
                    $values = array_values(array_map('strval', array_filter(is_array($raw) ? $raw : [], 'is_string')));
                    // null_unless: the list counts only while that checkbox is ticked; otherwise null ("no restriction").
                    $body->{$name} = isset($field['null_unless']) && !$on($form[(string) $field['null_unless']] ?? null) ? null : $values;
                    break;
                case 'datetime':
                    $value = is_string($raw) ? trim($raw) : '';
                    if ($value === '') {
                        $body->{$name} = null;
                    } else {
                        $body->{$name} = preg_match('/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/', $value) === 1 ? $value . ':00Z' : $value;
                    }
                    break;
                case 'list':
                    // One value per line or comma; blanks dropped.
                    $body->{$name} = array_values(array_filter(array_map('trim', preg_split('/[\r\n,]+/', is_string($raw) ? $raw : '') ?: []), static fn (string $v): bool => $v !== ''));
                    break;
                case 'pairs':
                    // One name=value per line. A line without "=" is sent as a name with an empty value, so the API
                    // names the line that is wrong instead of the form dropping it.
                    $pairs = new \stdClass();
                    foreach (preg_split('/\R/', is_string($raw) ? $raw : '') ?: [] as $line) {
                        if (trim($line) === '') {
                            continue;
                        }
                        [$key, $value] = array_pad(explode('=', $line, 2), 2, '');
                        $pairs->{trim($key)} = trim($value);
                    }
                    $body->{$name} = $pairs;
                    break;
                case 'password':
                    // An empty password field on an edit form means "keep the current password".
                    if (is_string($raw) && $raw !== '') {
                        $body->{$name} = $raw;
                    } elseif ($mode === 'create') {
                        $body->{$name} = '';
                    }
                    break;
                default:
                    $body->{$name} = is_string($raw) ? $raw : '';
                    if (($field['blank_null'] ?? false) === true && trim($body->{$name}) === '') {
                        // Left empty: none.
                        $body->{$name} = null;
                    }
            }
        }
        return $body;
    }

    /**
     * The form's values from an API resource, for an edit form.
     *
     * @param array<string, mixed> $resource
     * @param list<array<string, mixed>> $fields
     * @return array<string, mixed>
     */
    public static function fromResource(array $resource, array $fields): array
    {
        $values = [];
        foreach ($fields as $field) {
            $name = (string) $field['name'];
            if (isset($field['checked_if_set'])) {
                // A form-only checkbox that is ticked when the resource's field is not null.
                $values[$name] = ($resource[(string) $field['checked_if_set']] ?? null) !== null ? '1' : '';
                continue;
            }
            if (isset($field['in'])) {
                $inner = $resource[(string) $field['in']][$name] ?? null;
                $values[$name] = $field['type'] === 'checkbox' ? ($inner === true ? '1' : '') : (is_scalar($inner) ? (string) $inner : '');
                continue;
            }
            $value = ($field['blank'] ?? false) === true ? null : ($resource[$name] ?? null);
            $values[$name] = match ($field['type']) {
                'checkbox' => $value === true ? '1' : '',
                'checkboxes' => is_array($value) ? $value : [],
                'datetime' => is_string($value) ? (new \DateTimeImmutable($value))->format('Y-m-d\TH:i') : '',
                'password' => '',
                'list' => is_array($value) ? implode("\n", array_map('strval', $value)) : '',
                'pairs' => is_array($value) || $value instanceof \stdClass
                    ? implode("\n", array_map(static fn (string|int $k, mixed $v): string => $k . '=' . (is_scalar($v) ? (string) $v : ''), array_keys((array) $value), (array) $value))
                    : '',
                default => is_scalar($value) ? (string) $value : '',
            };
        }
        return $values;
    }

    /** The most characters a list's search box sends (ListQuery takes 100). */
    public const int SEARCH_MAX = 100;

    /**
     * A list's search text from the address bar, cut to what the API takes (QA report 19): the box itself stops at
     * 100 characters, so only an edited URL is longer, and it searches for its start rather than showing an error page.
     */
    public static function search(mixed $raw): string
    {
        return is_string($raw) ? trim(mb_substr(trim($raw), 0, self::SEARCH_MAX)) : '';
    }

    /**
     * API validation errors by form field ("" for errors without a field).
     *
     * @return array<string, string>
     */
    public static function errors(ApiResult $result): array
    {
        $errors = [];
        foreach ((array) ($result->body['errors'] ?? []) as $error) {
            $pointer = (string) ($error['pointer'] ?? '');
            $parts = explode('/', ltrim($pointer, '/'));
            $errors[$parts[0]] ??= (string) ($error['message'] ?? 'Not valid.');
            if (count($parts) === 2 && !ctype_digit($parts[1])) {
                // A member of an object field (limits/daily_messages) has its own form field.
                $errors[$parts[1]] ??= (string) ($error['message'] ?? 'Not valid.');
            }
        }
        if ($errors === []) {
            $errors[''] = (string) ($result->body['detail'] ?? 'Not valid.');
        }
        return $errors;
    }
}
