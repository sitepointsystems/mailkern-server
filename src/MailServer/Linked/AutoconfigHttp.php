<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Webhooks\SsrfException;

/**
 * The GET requests of the server lookup of a linked account (work item #1840): a mail domain's autoconfig file. The
 * host comes from an address a person typed, so LinkedAccountServers checks every URL first, the request is pinned to
 * the checked address, and a redirect is answered, never followed here: its target is checked as a URL of its own.
 *
 * The real one is CurlAutoconfigHttp. The test environment gets NoLiveAutoconfigHttp, which refuses every call; tests
 * use a fake (tests/Fakes/FakeAutoconfigHttp.php).
 */
interface AutoconfigHttp
{
    /**
     * @return array{status: int, body: string, location: ?string} location is the redirect's target as sent
     * @throws SsrfException when no answer came (connection, TLS, timeout)
     */
    public function get(string $url, string $host, int $port, string $ip, float $timeout): array;
}
