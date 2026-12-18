<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Extensions;

use Mailkern\MailServer\MailServerUnavailable;

/** Where the mail server's extension list is read: mk-mail's GET /internal/v1/extensions (#1427 S4). */
interface ExtensionSource
{
    /**
     * The HTTP status and the decoded answer; throws MailServerUnavailable when mk-mail cannot be reached or answers
     * what is not JSON.
     *
     * @return array{status: int, body: array<string, mixed>}
     */
    public function fetch(): array;
}
