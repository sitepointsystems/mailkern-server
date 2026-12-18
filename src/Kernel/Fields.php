<?php

declare(strict_types=1);

namespace Mailkern\Kernel;

/**
 * Field-by-field validation for the Rules classes. Collects every error with its JSON pointer, so one
 * refused request names every field that has to change; done() throws them together.
 */
final class Fields
{
    /** @var list<array{pointer: string, code: string, message: string}> */
    private array $errors = [];
    /** @var array<string, mixed> */
    private array $clean = [];

    /** @param array<string, mixed> $input */
    public function __construct(private readonly array $input)
    {
    }

    public function has(string $name): bool
    {
        return array_key_exists($name, $this->input);
    }

    public function error(string $name, string $code, string $message): void
    {
        $this->errors[] = ['pointer' => '/' . $name, 'code' => $code, 'message' => $message];
    }

    public function text(string $name, string $label, int $min, int $max, bool $required): self
    {
        if (!$this->has($name)) {
            if ($required) {
                $this->error($name, 'required', "$label is required.");
            }
            return $this;
        }
        $value = $this->input[$name];
        if (!is_string($value)) {
            $this->error($name, 'type', "$label must be text.");
            return $this;
        }
        $value = trim($value);
        $length = mb_strlen($value);
        if ($length < $min) {
            $this->error($name, $min <= 1 ? 'required' : 'min_length', $min <= 1 ? "$label is required." : "$label must be at least $min characters.");
        } elseif ($length > $max) {
            $this->error($name, 'max_length', "$label can be at most $max characters.");
        } elseif (preg_match('/[\x00-\x1F\x7F]/u', $value) === 1) {
            $this->error($name, 'format', "$label cannot contain control characters.");
        } else {
            $this->clean[$name] = $value;
        }
        return $this;
    }

    /** @param list<string> $allowed */
    public function enum(string $name, string $label, array $allowed, bool $required): self
    {
        if (!$this->has($name)) {
            if ($required) {
                $this->error($name, 'required', "$label is required.");
            }
            return $this;
        }
        $value = $this->input[$name];
        if (!is_string($value) || !in_array($value, $allowed, true)) {
            $this->error($name, 'enum', "$label must be one of: " . implode(', ', $allowed) . '.');
        } else {
            $this->clean[$name] = $value;
        }
        return $this;
    }

    public function bool(string $name, string $label): self
    {
        if (!$this->has($name)) {
            return $this;
        }
        if (!is_bool($this->input[$name])) {
            $this->error($name, 'type', "$label must be true or false.");
        } else {
            $this->clean[$name] = $this->input[$name];
        }
        return $this;
    }

    public function email(string $name, string $label, bool $required): self
    {
        if (!$this->has($name)) {
            if ($required) {
                $this->error($name, 'required', "$label is required.");
            }
            return $this;
        }
        $value = $this->input[$name];
        if (!is_string($value)) {
            $this->error($name, 'type', "$label must be text.");
            return $this;
        }
        $value = strtolower(trim($value));
        if (strlen($value) > 254 || filter_var($value, FILTER_VALIDATE_EMAIL) === false) {
            $this->error($name, 'format', "$label must be a valid e-mail address.");
        } else {
            $this->clean[$name] = $value;
        }
        return $this;
    }

    /** A time in the future, or null to clear it. Stored in the database format. */
    public function futureTime(string $name, string $label, \DateTimeImmutable $now): self
    {
        if (!$this->has($name)) {
            return $this;
        }
        $value = $this->input[$name];
        if ($value === null) {
            $this->clean[$name] = null;
            return $this;
        }
        $db = is_string($value) ? Time::fromApi($value) : null;
        if ($db === null) {
            $this->error($name, 'format', "$label must be a date and time like 2027-01-31T12:00:00Z.");
        } elseif (new \DateTimeImmutable($db, new \DateTimeZone('UTC')) <= $now) {
            $this->error($name, 'past', "$label must be in the future.");
        } else {
            $this->clean[$name] = $db;
        }
        return $this;
    }

    /**
     * A list of distinct values from $allowed.
     *
     * @param list<string> $allowed
     */
    public function set(string $name, string $label, array $allowed): self
    {
        if (!$this->has($name)) {
            return $this;
        }
        $value = $this->input[$name];
        if (!is_array($value) || !array_is_list($value)) {
            $this->error($name, 'type', "$label must be a list.");
            return $this;
        }
        foreach ($value as $i => $item) {
            if (!is_string($item) || !in_array($item, $allowed, true)) {
                $this->errors[] = ['pointer' => "/$name/$i", 'code' => 'enum', 'message' => "$label can only contain: " . implode(', ', $allowed) . '.'];
                return $this;
            }
        }
        if (count(array_unique($value)) !== count($value)) {
            $this->error($name, 'unique', "$label lists a value twice.");
            return $this;
        }
        $this->clean[$name] = array_values($value);
        return $this;
    }

    /** Refuse fields this operation does not take. @param list<string> $known */
    public function only(array $known): self
    {
        foreach (array_keys($this->input) as $name) {
            if (!in_array($name, $known, true)) {
                $this->error((string) $name, 'unknown_field', "There is no field \"$name\" here.");
            }
        }
        return $this;
    }

    /** Take a value that a Rules class checked itself. */
    public function accept(string $name, mixed $value): self
    {
        $this->clean[$name] = $value;
        return $this;
    }

    public function valid(string $name): bool
    {
        return array_key_exists($name, $this->clean);
    }

    public function value(string $name): mixed
    {
        return $this->clean[$name] ?? null;
    }

    /** @return array<string, mixed> the cleaned values; throws a 422 with every error */
    public function done(): array
    {
        if ($this->errors !== []) {
            throw Failure::validation($this->errors);
        }
        return $this->clean;
    }
}
