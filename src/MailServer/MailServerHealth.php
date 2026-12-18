<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

/**
 * mk-mail's /healthz on its internal port (docs/MAILSERVER.md section 1), read by the control plane for the virus
 * scanner's state (docs/VIRUS-SCANNING.md section 8, slice V5): the answer anyone on the container network gets, no
 * token. VirusScannerService checks every field it uses.
 */
interface MailServerHealth
{
    /**
     * The decoded answer of GET /healthz; throws MailServerUnavailable when mk-mail cannot be reached or does not
     * answer 200 with a JSON object.
     *
     * @return array<string, mixed>
     */
    public function health(): array;
}
