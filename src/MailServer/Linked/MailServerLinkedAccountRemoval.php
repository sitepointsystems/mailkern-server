<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\Kernel\Failure;
use Mailkern\MailServer\MailboxData;
use Mailkern\MailServer\MailServerUnavailable;

/**
 * The removal carried out by mk-mail (work item #1033; mailserver/internal/linked/remove.go), on its internal port:
 * linked-accounts/remove. mk-mail writes the removal down before it answers, and goes on with it after a restart.
 */
final class MailServerLinkedAccountRemoval implements LinkedAccountRemoval
{
    public const string REMOVE = 'linked-accounts/remove';

    public function __construct(private readonly MailboxData $mailServer)
    {
    }

    public function remove(LinkedAccount $account, string $tenantStoreId, string $mailboxStoreId, bool $keepMail): void
    {
        try {
            $answer = $this->mailServer->post(self::REMOVE, [
                'id' => $account->publicId, 'tenant_store_id' => $tenantStoreId, 'mailbox_store_id' => $mailboxStoreId,
                'store_id' => $account->storeId, 'keep_mail' => $keepMail,
            ]);
        } catch (MailServerUnavailable) {
            throw self::unavailable();
        }
        if ($answer['status'] === 200 && in_array($answer['body']['state'] ?? null, ['removed', 'removing'], true)) {
            return;
        }
        throw match ($answer['body']['code'] ?? null) {
            'over_quota' => Failure::conflict('over_quota', 'The mailbox has no room for the mail of the linked account. Make room or raise its quota, or remove the account without keeping its mail.'),
            'too_many_folders' => Failure::conflict('too_many_folders', 'The mailbox cannot hold the folders of the linked account too. Remove some folders first, or remove the account without keeping its mail.'),
            'folder_full' => Failure::conflict('folder_full', 'A folder would hold more messages than a folder can. Remove the account without keeping its mail, or move the mail first.'),
            default => self::unavailable(),
        };
    }

    private static function unavailable(): Failure
    {
        return Failure::unavailable('mail_server_unavailable', 'The mail server cannot remove the linked account\'s mail now. Nothing was changed; try again in a moment.');
    }
}
