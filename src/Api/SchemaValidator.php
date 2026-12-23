<?php

declare(strict_types=1);

namespace Mailkern\Api;

use Opis\JsonSchema\Errors\ValidationError;
use Opis\JsonSchema\Validator;

/**
 * Checks data against a JSON Schema from the OpenAPI document (request bodies on the way in; response
 * bodies in the contract tests). Errors come back with the JSON pointer of the field they concern.
 */
final class SchemaValidator
{
    private Validator $validator;

    public function __construct()
    {
        $this->validator = new Validator();
        $this->validator->setMaxErrors(20);
        $this->validator->setStopAtFirstError(false);
    }

    /**
     * @param array<string, mixed> $schema
     * @return list<array{pointer: string, code: string, message: string}>
     */
    public function errors(mixed $data, array $schema): array
    {
        $result = $this->validator->validate(self::toJson($data), self::toJson(self::forValidation($schema)));
        if ($result->isValid()) {
            return [];
        }
        $errors = [];
        $this->collect($result->error(), $errors);
        return $errors;
    }

    /** @param list<array{pointer: string, code: string, message: string}> $errors */
    private function collect(?ValidationError $error, array &$errors): void
    {
        if ($error === null) {
            return;
        }
        $subs = $error->subErrors();
        if ($subs !== [] && !in_array($error->keyword(), ['oneOf', 'anyOf'], true)) {
            foreach ($subs as $sub) {
                $this->collect($sub, $errors);
            }
            return;
        }
        $path = array_map('strval', $error->data()->fullPath());
        $args = $error->args();
        if ($error->keyword() === 'required' && isset($args['missing'][0])) {
            $path[] = (string) $args['missing'][0];
        }
        $pointer = $path === [] ? '' : '/' . implode('/', array_map(static fn (string $p): string => str_replace(['~', '/'], ['~0', '~1'], $p), $path));
        if ($error->keyword() === 'additionalProperties') {
            foreach ($args['properties'] ?? [] as $name) {
                $errors[] = ['pointer' => '/' . implode('/', array_merge(array_map('strval', $error->data()->fullPath()), [(string) $name])), 'code' => 'unknown_field', 'message' => "There is no field \"$name\" here."];
            }
            return;
        }
        [$code, $message] = $this->describe($error, $path);
        $errors[] = ['pointer' => $pointer, 'code' => $code, 'message' => $message];
    }

    /**
     * The same codes and wording as the Rules classes (Mailkern\Kernel\Fields), so a caller gets one
     * vocabulary whether the schema or a rule refused a field.
     *
     * @param list<string> $path
     * @return array{0: string, 1: string}
     */
    private function describe(ValidationError $error, array $path): array
    {
        $args = $error->args();
        $field = self::label($path);
        $schema = $error->schema()->info()->data();
        $max = is_object($schema) && isset($schema->maximum) && is_numeric($schema->maximum) ? self::number($schema->maximum) : null;
        return match ($error->keyword()) {
            'required' => ['required', $field . ' is required.'],
            'minLength' => (int) ($args['min'] ?? 0) <= 1 ? ['required', "$field is required."] : ['min_length', "$field must be at least {$args['min']} characters."],
            'maxLength' => ['max_length', "$field can be at most {$args['max']} characters."],
            // A number too large for an integer arrives as text: say the largest it may be (QA report 10).
            'type' => ['type', "$field must be " . self::typeName($args['expected'] ?? 'value') . ($max !== null ? ", at most $max" : '') . '.'],
            'enum', 'const' => ['enum', "$field must be one of: " . implode(', ', array_map(static fn (mixed $v): string => is_scalar($v) ? (string) $v : json_encode($v, JSON_THROW_ON_ERROR), self::allowed($error))) . '.'],
            'uniqueItems' => ['unique', "$field lists a value twice."],
            'minItems' => (int) ($args['min'] ?? 0) <= 1 ? ['required', 'Choose at least one value for ' . self::lower($field) . '.'] : ['min_items', "Choose at least {$args['min']} values for " . self::lower($field) . '.'],
            'maxItems' => ['max_items', "$field can have at most {$args['max']} values."],
            'minimum' => ['range', isset($args['min']) && is_numeric($args['min']) ? "$field must be at least " . self::number($args['min']) . '.' : "$field is out of range."],
            'maximum' => ['range', $max !== null ? "$field can be at most $max." : "$field is out of range."],
            'pattern' => ['format', "$field is not in the expected format."],
            default => ['invalid', "$field is not valid."],
        };
    }

    /**
     * Field names as people read them (QA report 10): the label a form shows where the key alone reads oddly
     * ("Url", "Bytes"), an item of a list as "Each value of …", never a bare index.
     */
    private const array LABELS = [
        'url' => 'URL', 'email' => 'E-mail address', 'event_types' => 'Events', 'scopes' => 'Scopes',
        'ses_connection_id' => 'SES connection', 'mail_from_domain' => 'MAIL FROM domain', 'reply_to' => 'Reply-To',
        'from_name' => 'From name', 'expires_at' => 'Expiry', 'scheduled_at' => 'Send at', 'protocols' => 'Protocols',
        'quota/bytes' => 'Quota in bytes', 'quota/messages' => 'Quota in messages',
        'send_limits/per_hour' => 'Send limit per hour', 'send_limits/per_day' => 'Send limit per day',
        'limits/daily_messages' => 'Daily message limit', 'limits/quarantine_bytes' => 'Quarantine cap in bytes',
        'soft_bounces/bounce_days' => 'Days with a soft bounce', 'soft_bounces/within_days' => 'The soft bounce window',
    ];

    /** @param list<string> $path */
    public static function label(array $path): string
    {
        if ($path === []) {
            return 'The body';
        }
        if (is_numeric(end($path))) {
            array_pop($path);
            if ($path === []) {
                return 'Each value of the list';
            }
            return 'Each value of ' . self::lower(self::named($path));
        }
        return self::named($path);
    }

    /** A label inside a sentence: "URL" and "SES connection" keep their capitals; "Scopes" becomes "scopes". */
    private static function lower(string $label): string
    {
        return preg_match('/^[A-Z][A-Z]/', $label) === 1 ? $label : lcfirst($label);
    }

    /** @param list<string> $path */
    private static function named(array $path): string
    {
        $last = (string) end($path);
        $pair = count($path) >= 2 ? $path[count($path) - 2] . '/' . $last : '';
        return self::LABELS[$pair] ?? self::LABELS[$last] ?? ucfirst(str_replace('_', ' ', $last));
    }

    /** A bound as people read it; 1 TiB, the largest mailbox quota, also by its name. */
    private static function number(mixed $n): string
    {
        $text = number_format((float) $n);
        return (float) $n === 1099511627776.0 ? "$text (1 TiB)" : $text;
    }

    /** @return list<mixed> the values an enum or const keyword allows */
    private static function allowed(ValidationError $error): array
    {
        $schema = $error->schema()->info()->data();
        if (!is_object($schema)) {
            return [];
        }
        if (isset($schema->enum) && is_array($schema->enum)) {
            return array_values($schema->enum);
        }
        return property_exists($schema, 'const') ? [$schema->const] : [];
    }

    private static function typeName(mixed $expected): string
    {
        $names = ['string' => 'text', 'integer' => 'a whole number', 'number' => 'a number', 'boolean' => 'true or false', 'array' => 'a list', 'object' => 'an object', 'null' => 'empty'];
        return implode(' or ', array_map(static fn (mixed $t): string => $names[(string) $t] ?? (string) $t, (array) $expected));
    }

    /**
     * OpenAPI keywords that JSON Schema does not know are dropped; "format" stays an annotation, as in
     * OpenAPI 3.1, because the Rules classes check formats with their own messages.
     *
     * @param array<string, mixed> $schema
     * @return array<string, mixed>
     */
    private static function forValidation(array $schema): array
    {
        unset($schema['format'], $schema['writeOnly'], $schema['readOnly'], $schema['example'], $schema['description']);
        foreach ($schema as $key => $value) {
            if (is_array($value)) {
                if ($key === 'properties') {
                    $schema[$key] = array_map(static fn (mixed $v): mixed => is_array($v) ? self::forValidation($v) : $v, $value);
                } elseif (array_is_list($value)) {
                    $schema[$key] = array_map(static fn (mixed $v): mixed => is_array($v) ? self::forValidation($v) : $v, $value);
                } elseif (!in_array($key, ['enum', 'const', 'default'], true)) {
                    $schema[$key] = self::forValidation($value);
                }
            }
        }
        return $schema;
    }

    /** PHP arrays to the objects and lists JSON Schema validators expect. */
    private static function toJson(mixed $value): mixed
    {
        return json_decode(json_encode($value, JSON_THROW_ON_ERROR | JSON_PRESERVE_ZERO_FRACTION), false, 512, JSON_THROW_ON_ERROR);
    }
}
