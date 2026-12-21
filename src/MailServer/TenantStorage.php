<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\Connection;
use Mailkern\Tenants\Tenant;

/**
 * What a tenant holds over all its mailboxes, against its storage cap (#1550, MAILSERVER.md section 2, "Quotas"). mk-mail
 * keeps the figure in its tenant counter (mailserver/internal/store/tenant_usage.go) and answers it on its internal
 * port: tenants/usage (mailserver/internal/usage/tenant.go). Nothing is kept here.
 *
 * counted is false until mk-mail's count after a start has seen every mailbox of the tenant: the figures are then a
 * lower bound and the cap is not enforced yet (decision Q7). A mail server that is not set, does not answer, or
 * answers what does not read gives no figures (null).
 */
final class TenantStorage
{
    public const string CALL = 'tenants/usage';

    public function __construct(private readonly Connection $db, private readonly ?MailboxData $mailServer)
    {
    }

    /** @return ?array{bytes: int, messages: int, counted: bool} */
    public function of(int $tenantId): ?array
    {
        if ($this->mailServer === null) {
            return null;
        }
        $store = $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenantId]);
        if ($store === null || $store === false || $store === '') {
            return null;
        }
        try {
            $answer = $this->mailServer->post(self::CALL, ['tenant_store_id' => (string) $store]);
        } catch (MailServerUnavailable) {
            return null;
        }
        $b = $answer['body'];
        if ($answer['status'] !== 200 || !is_int($b['bytes'] ?? null) || !is_int($b['messages'] ?? null) || !is_bool($b['counted'] ?? null) || $b['bytes'] < 0 || $b['messages'] < 0) {
            return null;
        }
        return ['bytes' => $b['bytes'], 'messages' => $b['messages'], 'counted' => $b['counted']];
    }

    /**
     * How full the tenant is in per cent: the fuller of bytes and messages against the cap, rounded down, and 100 at or
     * over it; null without a cap.
     *
     * @param array{bytes: int, messages: int} $used
     */
    public static function percent(array $used, ?int $capBytes, ?int $capMessages): ?int
    {
        $shares = [];
        if ($capBytes !== null && $capBytes > 0) {
            $shares[] = $used['bytes'] / $capBytes;
        }
        if ($capMessages !== null && $capMessages > 0) {
            $shares[] = $used['messages'] / $capMessages;
        }
        if ($shares === []) {
            return null;
        }
        $share = max($shares);
        return $share >= 1 ? 100 : (int) floor($share * 100);
    }

    /**
     * The usage report's storage object of one tenant; null when the mail server gives no figures.
     *
     * @return ?array{bytes: int, messages: int, cap_bytes: ?int, cap_messages: ?int, percent: ?int, counted: bool}
     */
    public function report(Tenant $tenant): ?array
    {
        $used = $this->of($tenant->id);
        if ($used === null) {
            return null;
        }
        $capBytes = $tenant->storageCapBytes();
        $capMessages = $tenant->storageCapMessages();
        return [
            'bytes' => $used['bytes'],
            'messages' => $used['messages'],
            'cap_bytes' => $capBytes,
            'cap_messages' => $capMessages,
            'percent' => self::percent($used, $capBytes, $capMessages),
            'counted' => $used['counted'],
        ];
    }
}
