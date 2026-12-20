<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\Connection;

/**
 * What the mailboxes hold (#945), for their quota use in mailboxes.list and .get and on the tenant dashboard. mk-mail
 * keeps it in its store (mailserver/internal/store/quota.go) and answers it on its internal port: mailboxes/usage
 * (mailserver/internal/usage), one call for up to MAX mailboxes of one tenant. Nothing is kept here.
 *
 * A mail server that is not set, does not answer, or answers what does not read gives no figures: the use is then
 * null (not known), and nothing else of the mailboxes changes. A mailbox it left out (its index cannot be read) is
 * null too.
 */
final class MailboxUsage
{
    public const string CALL = 'mailboxes/usage';
    public const int MAX = 200;

    public function __construct(private readonly Connection $db, private readonly ?MailboxData $mailServer)
    {
    }

    /**
     * @param list<int> $mailboxIds one tenant's mailboxes (rows of mailboxes); at most MAX are asked for
     * @return array<int, array{bytes: int, messages: int}> by mailbox id; a mailbox with no figures is not in it
     */
    public function of(int $tenantId, array $mailboxIds): array
    {
        $mailboxIds = array_slice(array_values(array_unique($mailboxIds)), 0, self::MAX);
        if ($this->mailServer === null || $mailboxIds === []) {
            return [];
        }
        $marks = implode(',', array_fill(0, count($mailboxIds), '?'));
        $rows = $this->db->rows(
            "SELECT m.id, m.store_id, t.mail_store_id FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.tenant_id = ? AND m.id IN ($marks)",
            [$tenantId, ...$mailboxIds],
        );
        $byStore = [];
        $tenantStore = null;
        foreach ($rows as $row) {
            if ($row['store_id'] === null || $row['mail_store_id'] === null) {
                continue;
            }
            $byStore[(string) $row['store_id']] = (int) $row['id'];
            $tenantStore = (string) $row['mail_store_id'];
        }
        if ($tenantStore === null) {
            return [];
        }
        try {
            $answer = $this->mailServer->post(self::CALL, ['tenant_store_id' => $tenantStore, 'mailbox_store_ids' => array_keys($byStore)]);
        } catch (MailServerUnavailable) {
            return [];
        }
        $usage = $answer['body']['usage'] ?? null;
        if ($answer['status'] !== 200 || !is_array($usage)) {
            return [];
        }
        $out = [];
        foreach ($byStore as $storeId => $id) {
            $u = $usage[$storeId] ?? null;
            if (is_array($u) && is_int($u['bytes'] ?? null) && is_int($u['messages'] ?? null) && $u['bytes'] >= 0 && $u['messages'] >= 0) {
                $out[$id] = ['bytes' => $u['bytes'], 'messages' => $u['messages']];
            }
        }
        return $out;
    }

    /**
     * The API's usage object of one mailbox: what it holds and, where it has a quota, how full it is in per cent
     * (the larger of bytes and messages, rounded down; 100 when at or over it); null when not known.
     *
     * @param ?array{bytes: int, messages: int} $used
     * @return ?array{bytes: int, messages: int, percent: ?int}
     */
    public static function toApi(?array $used, ?int $quotaBytes, ?int $quotaMessages): ?array
    {
        if ($used === null) {
            return null;
        }
        $shares = [];
        if ($quotaBytes !== null && $quotaBytes > 0) {
            $shares[] = $used['bytes'] / $quotaBytes;
        }
        if ($quotaMessages !== null && $quotaMessages > 0) {
            $shares[] = $used['messages'] / $quotaMessages;
        }
        return $used + ['percent' => $shares === [] ? null : min(100, (int) floor(max($shares) * 100))];
    }
}
