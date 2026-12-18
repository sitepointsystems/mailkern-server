<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Kernel\RedisProvider;

/**
 * The platform dashboard's tenant-by-tenant scan, kept in Redis (work item #961): reading the limits, health and open
 * notices of 200 tenants takes about a thousand API calls, so a reload within a minute shows the figures of the last
 * scan with their age. The key holds the operator and a digest of the tenant list, so a tenant created, changed or
 * deleted starts a new scan, and one operator never sees what another's rights gathered. Redis being away costs the
 * speed, never the page.
 */
final class PlatformScanCache
{
    /** How long a scan is shown (seconds). */
    public const int TTL = 60;

    public function __construct(private readonly RedisProvider $redis)
    {
    }

    /** @return array<string, mixed>|null */
    public function get(string $key): ?array
    {
        try {
            $raw = $this->redis->get()->get(self::PREFIX . $key);
        } catch (\Throwable) {
            return null;
        }
        $decoded = is_string($raw) ? json_decode($raw, true) : null;
        return is_array($decoded) ? $decoded : null;
    }

    /** @param array<string, mixed> $scan */
    public function put(string $key, array $scan): void
    {
        try {
            $this->redis->get()->setex(self::PREFIX . $key, self::TTL, json_encode($scan, JSON_THROW_ON_ERROR));
        } catch (\Throwable) {
            // The cache only saves time: a page never fails for it.
        }
    }

    private const string PREFIX = 'mk:platform-scan:';
}
