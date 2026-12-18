<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Discovery;

use Mailkern\MailServer\MailServerUnavailable;

/**
 * mk-mail's eDiscovery calls (M8.4, work item #469; mailserver/internal/discovery): PHP never reads the mail store,
 * it asks mk-mail. The body names the tenant's mail store id and the store ids of the mailboxes searched, with the
 * conditions, the cursor and the limit, as mk-mail's discovery.Request.
 */
interface MailDiscovery
{
    /**
     * POST /internal/v1/discovery/search. Returns the HTTP status and the decoded answer; throws MailServerUnavailable
     * when mk-mail cannot be reached or answers what is not JSON.
     *
     * @param array<string, mixed> $body
     * @return array{status: int, body: array<string, mixed>}
     */
    public function search(array $body): array;

    /**
     * POST /internal/v1/discovery/export. When mk-mail answers 200, $begin is called once, before the first byte, and
     * then $write with the ZIP's bytes as they come; $write returning false (the client is gone) stops the transfer.
     * Any other answer is returned decoded in body, and nothing is written. complete says the transfer ended as
     * mk-mail ended it; a ZIP cut short by either side is not complete. Throws MailServerUnavailable when mk-mail
     * cannot be reached before its answer begins.
     *
     * @param array<string, mixed> $body
     * @param \Closure(): void $begin
     * @param \Closure(string): bool $write
     * @return array{status: int, body: array<string, mixed>, bytes: int, complete: bool}
     */
    public function export(array $body, \Closure $begin, \Closure $write): array;
}
