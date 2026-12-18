<?php

declare(strict_types=1);

namespace Mailkern\MailServer\DomainConnect;

use Mailkern\Webhooks\SsrfException;

/** Domain Connect discovery in the test environment (APP_ENV=test): every request is refused before a connection. */
final class NoLiveDomainConnectHttp implements DomainConnectHttp
{
    public const string MESSAGE = 'Live Domain Connect calls are switched off in the test environment.';

    public function get(string $url, string $host, int $port, string $ip, float $timeout): array
    {
        throw new SsrfException(self::MESSAGE);
    }
}
