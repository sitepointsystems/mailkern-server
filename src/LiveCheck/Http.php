<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/** One HTTP request, answered whatever its status. Redirects are never followed (the key must not travel on). */
interface Http
{
    /**
     * @param list<string> $headers header lines, "Name: value"
     * @throws HttpFailed when no answer came (connection, TLS, timeout)
     */
    public function request(string $method, string $url, array $headers, ?string $body): HttpReply;
}
