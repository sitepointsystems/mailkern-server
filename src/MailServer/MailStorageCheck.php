<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\Connection;
use Mailkern\Notices\Notice;
use Mailkern\Notices\NoticeService;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * mail_storage.check (#1550 S4, decision Q9): every 15 minutes, each live tenant with a storage cap, or with a storage
 * notice still in its crossing, is measured against its cap (TenantStorage, mk-mail's tenant counter). At 90 % the
 * owners get mail_storage_high, at 100 % mail_storage_full, each once per crossing; below 85 %, or without a cap, the
 * crossing ends (NoticeService::storageEased). The owners see an open notice as the banner on every tenant page, and
 * get it by e-mail where the tenant's sending is set up.
 *
 * A tenant mk-mail has not counted yet after a start (counted false), or whose figures it does not give, is left as it
 * is until the next run: nothing opens or ends on a figure that is not known.
 */
final class MailStorageCheck
{
    public const int HIGH = 90;
    public const int FULL = 100;
    public const int EASED_BELOW = 85;

    public function __construct(
        private readonly Connection $db,
        private readonly TenantRepository $tenants,
        private readonly TenantStorage $storage,
        private readonly NoticeService $notices,
    ) {
    }

    /** @return array{checked: int, opened: int, ended: int, unknown: int} */
    public function run(): array
    {
        $ids = array_map('intval', $this->db->column(
            "SELECT t.id FROM tenants t WHERE t.deleted_at IS NULL AND t.mail_store_id IS NOT NULL AND ("
            . "JSON_VALUE(t.limits, '$.mail_storage_bytes') IS NOT NULL OR JSON_VALUE(t.limits, '$.mail_storage_messages') IS NOT NULL"
            . " OR EXISTS (SELECT 1 FROM notices n WHERE n.tenant_id = t.id AND n.kind IN ('mail_storage_high', 'mail_storage_full') AND n.state <> 'resolved')"
            . ") ORDER BY t.id",
        ));
        $c = ['checked' => 0, 'opened' => 0, 'ended' => 0, 'unknown' => 0];
        foreach ($ids as $id) {
            $tenant = $this->tenants->byId($id);
            if ($tenant === null) {
                continue;
            }
            $c['checked']++;
            if ($tenant->storageCapBytes() === null && $tenant->storageCapMessages() === null) {
                $c['ended'] += $this->notices->storageEased($tenant, 'the tenant has no storage cap any more');
                continue;
            }
            $report = $this->storage->report($tenant);
            if ($report === null || !$report['counted'] || $report['percent'] === null) {
                $c['unknown']++;
                continue;
            }
            $c = $this->apply($tenant, $report, $c);
        }
        return $c;
    }

    /**
     * @param array{bytes: int, messages: int, cap_bytes: ?int, cap_messages: ?int, percent: ?int, counted: bool} $report
     * @param array{checked: int, opened: int, ended: int, unknown: int} $c
     * @return array{checked: int, opened: int, ended: int, unknown: int}
     */
    private function apply(Tenant $tenant, array $report, array $c): array
    {
        $percent = (int) $report['percent'];
        if ($percent < self::EASED_BELOW) {
            $c['ended'] += $this->notices->storageEased($tenant, 'the mail storage is below ' . self::EASED_BELOW . ' % of the cap');
            return $c;
        }
        $kind = $percent >= self::FULL ? Notice::STORAGE_FULL : ($percent >= self::HIGH ? Notice::STORAGE_HIGH : null);
        if ($kind !== null && $this->notices->storageLevel($tenant, $kind, $percent, self::usedText($report)) !== null) {
            $c['opened']++;
        }
        return $c;
    }

    /**
     * What is used of what, in words, for the fuller of the two: "45 of 50 GiB" or "900,000 of 1,000,000 messages".
     *
     * @param array{bytes: int, messages: int, cap_bytes: ?int, cap_messages: ?int} $report
     */
    public static function usedText(array $report): string
    {
        $byBytes = $report['cap_bytes'] !== null ? $report['bytes'] / $report['cap_bytes'] : -1;
        $byMessages = $report['cap_messages'] !== null ? $report['messages'] / $report['cap_messages'] : -1;
        if ($byMessages > $byBytes) {
            return number_format($report['messages']) . ' of ' . number_format((int) $report['cap_messages']) . ' messages';
        }
        return self::gib($report['bytes']) . ' of ' . self::gib((int) $report['cap_bytes']) . ' GiB';
    }

    private static function gib(int $bytes): string
    {
        $g = $bytes / (1 << 30);
        return $g >= 10 || $g === floor($g) ? number_format(floor($g)) : rtrim(rtrim(number_format($g, 1), '0'), '.');
    }
}
