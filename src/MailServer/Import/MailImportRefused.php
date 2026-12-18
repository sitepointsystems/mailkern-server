<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

/**
 * A source refused a sign-in. $reason is a short code the import keeps as its state_reason: sign_in_declined (the
 * person said no), sign_in_expired (the code ran out), sign_in_refused (anything else). The message says what happened
 * in words for people, never a token or a handle.
 */
final class MailImportRefused extends \RuntimeException
{
    /** And for an IMAP account (slice I5): certificate_refused, tls_unavailable, address_refused. */
    /** admin_consent_required (#1117): Microsoft asks an administrator of the organisation to consent to a permission first. */
    public const array REASONS = ['sign_in_declined', 'sign_in_expired', 'sign_in_refused', 'admin_consent_required', 'certificate_refused', 'tls_unavailable', 'address_refused'];

    public function __construct(public readonly string $reason, string $message)
    {
        if (!in_array($reason, self::REASONS, true)) {
            throw new \InvalidArgumentException("Unknown sign-in refusal $reason.");
        }
        parent::__construct($message);
    }
}
