<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Kernel\Failure;

/**
 * Removes the mail server's copy of a linked account's mail (work item #1033), before the account itself is removed.
 */
interface LinkedAccountRemoval
{
    /**
     * With $keepMail the copied mail goes into a folder named after the linked address in the person's own mailbox,
     * else it is deleted; nothing of the copy, or its quota, is left then. It is done, or will be done whatever happens
     * now, when this returns; a Failure (over_quota, too_many_folders, folder_full, mail_server_unavailable) changed
     * nothing. Asked again for the same account it does nothing more.
     *
     * @throws Failure
     */
    public function remove(LinkedAccount $account, string $tenantStoreId, string $mailboxStoreId, bool $keepMail): void;
}
