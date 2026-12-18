<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

use Mailkern\MailServer\MailboxData;
use Mailkern\MailServer\MailServerUnavailable;

/**
 * The progress mk-mail keeps of each linked account's copy (#1155, S4; mailserver/internal/linked/progress.go), on its
 * internal port: linked-accounts/progress with the person's own mailbox. A mail server that does not answer, and an
 * answer that does not read, tell of no account: the progress is then null, and nothing else of the account changes.
 */
final class MailServerLinkedAccountProgress implements LinkedAccountProgress
{
    public const string PROGRESS = 'linked-accounts/progress';

    /** mk-mail's states, and JMAP's names of them. */
    private const array STATES = ['starting' => 'starting', 'copying' => 'copying', 'in_step' => 'inStep'];

    public function __construct(private readonly MailboxData $mailServer)
    {
    }

    public function of(string $tenantStoreId, string $mailboxStoreId): array
    {
        try {
            $answer = $this->mailServer->post(self::PROGRESS, ['tenant_store_id' => $tenantStoreId, 'mailbox_store_id' => $mailboxStoreId]);
        } catch (MailServerUnavailable) {
            return [];
        }
        $accounts = $answer['body']['accounts'] ?? null;
        if ($answer['status'] !== 200 || !is_array($accounts)) {
            return [];
        }
        $out = [];
        foreach ($accounts as $id => $p) {
            $read = is_string($id) ? self::read($p) : null;
            if ($read !== null) {
                $out[$id] = $read;
            }
        }
        return $out;
    }

    /** @return array{state: string, pulled: int, total: ?int, lastSync: ?string}|null */
    private static function read(mixed $p): ?array
    {
        if (!is_array($p) || !is_string($p['state'] ?? null) || !isset(self::STATES[$p['state']])) {
            return null;
        }
        $pulled = $p['pulled'] ?? null;
        $total = $p['total'] ?? null;
        $last = $p['last_sync'] ?? null;
        if (!is_int($pulled) || $pulled < 0 || ($total !== null && (!is_int($total) || $total < 0))) {
            return null;
        }
        if ($last !== null) {
            $at = is_string($last) ? \DateTimeImmutable::createFromFormat('Y-m-d\TH:i:s\Z', $last, new \DateTimeZone('UTC')) : false;
            if ($at === false) {
                return null;
            }
            $last = $at->format('Y-m-d\TH:i:s\Z');
        }
        return ['state' => self::STATES[$p['state']], 'pulled' => $pulled, 'total' => $total, 'lastSync' => $last];
    }
}
