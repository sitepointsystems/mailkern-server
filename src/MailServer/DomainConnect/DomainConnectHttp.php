<?php

declare(strict_types=1);

namespace Mailkern\MailServer\DomainConnect;

use Mailkern\Webhooks\SsrfException;

/**
 * The GET requests of Domain Connect discovery (work item #602): a DNS provider's settings for a zone and whether it
 * supports Mailkern's template. The host comes from the domain's own `_domainconnect` TXT record, which the tenant
 * controls, so the caller checks every URL with the SsrfGuard first and the request is pinned to the checked address,
 * follows no redirect and reads at most SsrfGuard::MAX_BODY_BYTES.
 *
 * The real one is CurlDomainConnectHttp. The test environment gets NoLiveDomainConnectHttp, which refuses every call;
 * tests use a fake (tests/Fakes/FakeDomainConnectHttp.php).
 */
interface DomainConnectHttp
{
    /**
     * @return array{status: int, body: string}
     * @throws SsrfException when no answer came (connection, TLS, timeout)
     */
    public function get(string $url, string $host, int $port, string $ip, float $timeout): array;
}
