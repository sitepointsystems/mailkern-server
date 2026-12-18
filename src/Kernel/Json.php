<?php

declare(strict_types=1);

namespace Mailkern\Kernel;

/** Copied from HeySender (Shared/Json), reduced to what Mailkern uses. */
final class Json
{
    public static function encode(mixed $value): string
    {
        return json_encode($value, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE | JSON_PRESERVE_ZERO_FRACTION);
    }

    /** @return array<string, mixed> */
    public static function decodeObject(?string $json): array
    {
        if ($json === null || trim($json) === '') {
            return [];
        }
        $value = json_decode($json, true, 64, JSON_THROW_ON_ERROR);
        return is_array($value) ? $value : [];
    }

    /** @return array<int|string, mixed> a JSON array or object as a PHP array; [] for anything else */
    public static function decodeArray(string $json): array
    {
        $value = json_decode($json, true, 64, JSON_THROW_ON_ERROR);
        return is_array($value) ? $value : [];
    }
}
