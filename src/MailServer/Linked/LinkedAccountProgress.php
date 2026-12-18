<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

/**
 * How far each linked account of a mailbox has got (#1155, S4): its copy against the messages at the other server, and
 * the last sync. Shown as LinkedAccount's `progress` (docs/MAILSERVER.md, "How far a linked account has got").
 */
interface LinkedAccountProgress
{
    /**
     * The progress of each linked account of the mailbox with these store ids, by the account's public id. An account
     * the mail server does not tell of, and every one when it cannot be asked, is not in it.
     *
     * @return array<string, array{state: string, pulled: int, total: ?int, lastSync: ?string}>
     */
    public function of(string $tenantStoreId, string $mailboxStoreId): array;
}
