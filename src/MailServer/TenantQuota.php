<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\Failure;
use Mailkern\Tenants\Tenant;

/**
 * A mailbox's quota against its tenant's settings (#1550, MAILSERVER.md section 2).
 *
 * - The tenant's default quota is copied into a mailbox or shared mailbox created without a quota of its own
 *   (decision Q3), key by key: a quota left out gets the default, null or 0 stays "no limit".
 * - The quotas of a tenant's mailboxes may add up to more than its storage cap (decision Q4), but a single quota
 *   above the cap could never be reached and is refused.
 */
final class TenantQuota
{
    /**
     * The quota to store at create: what was given, else the tenant's default.
     *
     * @param array<string, mixed> $clean the cleaned input (MailRules), with quota_bytes / quota_messages when given
     * @return array{quota_bytes: ?int, quota_messages: ?int}
     */
    public static function atCreate(Tenant $tenant, array $clean): array
    {
        $quota = [
            'quota_bytes' => array_key_exists('quota_bytes', $clean) ? self::int($clean['quota_bytes']) : $tenant->mailDefaultQuotaBytes,
            'quota_messages' => array_key_exists('quota_messages', $clean) ? self::int($clean['quota_messages']) : $tenant->mailDefaultQuotaMessages,
        ];
        self::refuseAboveCap($tenant, $quota['quota_bytes'], $quota['quota_messages']);
        return $quota;
    }

    /** A single quota above the tenant's storage cap is a 422 (decision Q4). */
    public static function refuseAboveCap(Tenant $tenant, ?int $bytes, ?int $messages): void
    {
        $capBytes = $tenant->storageCapBytes();
        if ($bytes !== null && $bytes > 0 && $capBytes !== null && $bytes > $capBytes) {
            throw Failure::field('/quota/bytes', 'above_tenant_cap', "A mailbox's quota cannot be above the tenant's mail storage cap (" . number_format($capBytes) . ' bytes).');
        }
        $capMessages = $tenant->storageCapMessages();
        if ($messages !== null && $messages > 0 && $capMessages !== null && $messages > $capMessages) {
            throw Failure::field('/quota/messages', 'above_tenant_cap', "A mailbox's quota cannot be above the tenant's cap on stored messages (" . number_format($capMessages) . ').');
        }
    }

    /**
     * The tenant's cap as mk-mail reads it in the mailbox answer (tenant_storage): 0 for no cap.
     *
     * @return array{bytes: int, messages: int}
     */
    public static function forMailServer(?int $capBytes, ?int $capMessages): array
    {
        return ['bytes' => $capBytes ?? 0, 'messages' => $capMessages ?? 0];
    }

    private static function int(mixed $value): ?int
    {
        return is_int($value) && $value > 0 ? $value : null;
    }
}
