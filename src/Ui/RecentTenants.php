<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Kernel\RedisProvider;

/**
 * The tenants a person opened last (work items #719 and #742): an operator's fill the header's tenant switcher, a
 * member's say whose sections their account pages show. The five newest, per user, in Redis for 30 days. Only the public id and the name are kept; the name is read again through the API
 * whenever the tenant is opened, and a deleted tenant leaves the list when it is opened again. Redis being away
 * costs the list, never the page.
 */
final class RecentTenants
{
    public const int KEEP = 5;
    private const int TTL = 30 * 86400;

    public function __construct(private readonly RedisProvider $redis)
    {
    }

    public function remember(int $userId, string $tenantPublicId, string $name): void
    {
        $list = array_values(array_filter($this->list($userId), static fn (array $t): bool => $t['id'] !== $tenantPublicId));
        array_unshift($list, ['id' => $tenantPublicId, 'name' => $name]);
        $this->save($userId, $list);
    }

    /** A tenant that was deleted, when it is opened again. */
    public function forget(int $userId, string $tenantPublicId): void
    {
        $list = $this->list($userId);
        $kept = array_values(array_filter($list, static fn (array $t): bool => $t['id'] !== $tenantPublicId));
        if (count($kept) !== count($list)) {
            $this->save($userId, $kept);
        }
    }

    /** @param list<array{id: string, name: string}> $list */
    private function save(int $userId, array $list): void
    {
        try {
            $this->redis->get()->setex(self::key($userId), self::TTL, json_encode(array_slice($list, 0, self::KEEP), JSON_THROW_ON_ERROR));
        } catch (\Throwable) {
            // The list is a convenience: a page never fails for it.
        }
    }

    /** @return list<array{id: string, name: string}> newest first */
    public function list(int $userId): array
    {
        try {
            $raw = $this->redis->get()->get(self::key($userId));
        } catch (\Throwable) {
            return [];
        }
        $decoded = is_string($raw) ? json_decode($raw, true) : null;
        $out = [];
        foreach (is_array($decoded) ? $decoded : [] as $item) {
            if (is_array($item) && is_string($item['id'] ?? null) && is_string($item['name'] ?? null)) {
                $out[] = ['id' => $item['id'], 'name' => $item['name']];
            }
        }
        return $out;
    }

    private static function key(int $userId): string
    {
        return 'mk:recent-tenants:' . $userId;
    }
}
