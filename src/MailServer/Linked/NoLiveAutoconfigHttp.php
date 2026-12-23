<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Webhooks\SsrfException;

/** The server lookup in the test environment (APP_ENV=test): every request is refused before a connection. */
final class NoLiveAutoconfigHttp implements AutoconfigHttp
{
    public const string MESSAGE = 'Live autoconfig requests are switched off in the test environment.';

    public function get(string $url, string $host, int $port, string $ip, float $timeout): array
    {
        throw new SsrfException(self::MESSAGE);
    }
}
