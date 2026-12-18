<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

/**
 * The mail server answered that the IMAP server could not be reached now (its 502), as against the mail server not
 * answering at all: on a port other than 993 the first is told as check_failed, like a refusal (#1054).
 */
final class ImapServerUnreachable extends \RuntimeException
{
}
