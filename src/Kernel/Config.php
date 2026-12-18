<?php

declare(strict_types=1);

namespace Mailkern\Kernel;

/**
 * Settings from the environment, and only from the environment (Coolify fills it in; .env.example
 * lists every variable). Missing required values are reported together, so one failed start names
 * everything that has to be set.
 */
final class Config
{
    /** @param array<string, string> $values */
    private function __construct(private readonly array $values)
    {
    }

    public static function fromEnvironment(): self
    {
        $values = [];
        foreach (getenv() as $name => $value) {
            $values[(string) $name] = (string) $value;
        }
        return new self($values);
    }

    /** @param array<string, string> $values */
    public static function fromArray(array $values): self
    {
        return new self($values);
    }

    /** @param list<string> $names */
    public function requireAll(array $names): void
    {
        $missing = array_values(array_filter($names, fn (string $n): bool => trim($this->values[$n] ?? '') === ''));
        if ($missing !== []) {
            throw new ConfigException('Missing required setting(s): ' . implode(', ', $missing) . '. Set them in the environment and start again.');
        }
    }

    public function string(string $name, ?string $default = null): string
    {
        $value = $this->values[$name] ?? '';
        if (trim($value) !== '') {
            return $value;
        }
        if ($default === null) {
            throw new ConfigException("Missing required setting: $name.");
        }
        return $default;
    }

    public function int(string $name, int $default): int
    {
        $value = trim($this->values[$name] ?? '');
        if ($value === '') {
            return $default;
        }
        if (preg_match('/^-?\d+$/', $value) !== 1) {
            throw new ConfigException("Setting $name must be a whole number, got '$value'.");
        }
        return (int) $value;
    }
}
