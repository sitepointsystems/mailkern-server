<?php

declare(strict_types=1);

namespace Mailkern\Kernel;

/** Times as the API shows them: RFC 3339 in UTC with milliseconds, from the database's DATETIME(3). */
final class Time
{
    public static function api(?string $db): ?string
    {
        if ($db === null) {
            return null;
        }
        return (new \DateTimeImmutable($db, new \DateTimeZone('UTC')))->format('Y-m-d\TH:i:s.v\Z');
    }

    /** Parse an RFC 3339 time from the API into the database format; null when it is not one. */
    public static function fromApi(string $value): ?string
    {
        if (preg_match('/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,6})?(Z|[+-]\d{2}:\d{2})$/', $value) !== 1) {
            return null;
        }
        try {
            return (new \DateTimeImmutable($value))->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d H:i:s.v');
        } catch (\Exception) {
            return null;
        }
    }
}
