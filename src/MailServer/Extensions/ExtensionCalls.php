<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Extensions;

use Mailkern\Db\Connection;
use Mailkern\MailServer\MailboxData;
use Mailkern\MailServer\MailServerUnavailable;

/**
 * The set-up calls of the mail server's extensions (#1491; ext API 1.2, mailserver/ext/setup.go): POST
 * /internal/v1/ext/<extension>/<call> with the mailbox's store ids and the call's fields, for the parts the control
 * plane answers on an extension's behalf (Autodiscover, Apple profile kinds). The answer is the body of a 200, or
 * null for anything else (the mail server unreachable, the call refused): the caller then answers as if the
 * extension had nothing to say.
 */
final class ExtensionCalls
{
    public function __construct(private readonly ?MailboxData $data, private readonly ?Connection $db = null)
    {
    }

    /**
     * @param array{tenant: string, mailbox: string} $store the mailbox's store ids
     * @param array<string, string> $fields
     * @return ?array<string, mixed>
     */
    public function ask(string $extension, string $call, array $store, array $fields): ?array
    {
        if ($this->data === null || preg_match('/\A[a-z][a-z0-9]{0,31}\z/', $extension) !== 1) {
            return null;
        }
        try {
            $answer = $this->data->post('ext/' . $extension . '/' . $call, ['tenant' => $store['tenant'], 'mailbox' => $store['mailbox']] + $fields);
        } catch (MailServerUnavailable|\InvalidArgumentException) {
            return null;
        }
        return $answer['status'] === 200 ? $answer['body'] : null;
    }

    /**
     * A mailbox's store ids by its internal id; null when it has none (or there is no database here).
     *
     * @return ?array{tenant: string, mailbox: string}
     */
    public function storeOf(int $mailboxId): ?array
    {
        $row = $this->db?->row('SELECT m.store_id, t.mail_store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.id = ?', [$mailboxId]);
        if ($row === null || !is_string($row['store_id'] ?? null) || !is_string($row['mail_store_id'] ?? null) || $row['mail_store_id'] === '') {
            return null;
        }
        return ['tenant' => $row['mail_store_id'], 'mailbox' => $row['store_id']];
    }
}
