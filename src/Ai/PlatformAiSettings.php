<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ai;

use Mailkern\Kernel\Time;

/**
 * The platform operator's AI assist setting (work item #1880): one OpenRouter key for every tenant without a key of its
 * own. Like TenantAiSettings it says whether a key is kept, never the key. Version 0 is never saved: off, no key, no
 * model, no shared cap, $10 a month per tenant, zero-retention providers only, global.
 */
final readonly class PlatformAiSettings
{
    public const int DEFAULT_TENANT_CAP_MICRO_USD = 10_000_000;

    /**
     * @param ?int $capMicroUsd the most all tenants on the key may spend in a month together; null until the operator sets it
     * @param int $tenantCapMicroUsd the most one tenant may spend of it in a month
     */
    public function __construct(
        public bool $enabled = false,
        public bool $keySet = false,
        public ?string $keySetAt = null,
        public ?string $keySetBy = null,
        public ?string $model = null,
        public ?int $capMicroUsd = null,
        public int $tenantCapMicroUsd = self::DEFAULT_TENANT_CAP_MICRO_USD,
        public bool $zeroRetention = true,
        public string $region = TenantAiSettings::REGION_GLOBAL,
        public ?string $spentMonth = null,
        public int $spentMicroUsd = 0,
        public ?string $lastError = null,
        public ?string $lastErrorAt = null,
        public int $version = 0,
        public ?string $updatedAt = null,
        public ?string $updatedBy = null,
    ) {
    }

    /** @param array<string, mixed>|null $row the row of platform_ai_settings; key_sealed is only looked at for whether it is there */
    public static function fromRow(?array $row): self
    {
        if ($row === null) {
            return new self();
        }
        $text = static fn (mixed $v): ?string => $v === null || $v === '' ? null : (string) $v;
        $region = (string) $row['region'];
        $error = $text($row['last_error']);
        $known = in_array($error, TenantAiSettings::ERRORS, true);
        return new self(
            enabled: (bool) $row['enabled'],
            keySet: $text($row['key_sealed']) !== null,
            keySetAt: $text($row['key_set_at']),
            keySetBy: $text($row['key_set_by_label']),
            model: $text($row['model']),
            capMicroUsd: $row['cap_micro_usd'] === null ? null : (int) $row['cap_micro_usd'],
            tenantCapMicroUsd: (int) $row['tenant_cap_micro_usd'],
            zeroRetention: (bool) $row['zero_retention'],
            region: in_array($region, TenantAiSettings::REGIONS, true) ? $region : TenantAiSettings::REGION_GLOBAL,
            spentMonth: $text($row['spent_month']),
            spentMicroUsd: (int) $row['spent_micro_usd'],
            lastError: $known ? $error : null,
            lastErrorAt: $known ? $text($row['last_error_at']) : null,
            version: (int) $row['version'],
            updatedAt: $text($row['updated_at']),
            updatedBy: $text($row['updated_by_label']),
        );
    }

    /** Whether the key serves tenants: switched on, with a key, a model and a shared cap. */
    public function active(): bool
    {
        return $this->enabled && $this->keySet && $this->model !== null && $this->capMicroUsd !== null;
    }

    /** What the tenants on the key spent together in the month (YYYY-MM); the count is of its own month only. */
    public function spentIn(string $month): int
    {
        return $this->spentMonth === $month ? $this->spentMicroUsd : 0;
    }

    /**
     * What platform_ai.* answer to a platform operator (#1884). The key is only "set" or not, with when and by whom.
     *
     * @param array{tenants_on_key: int, tenants: list<array{tenant_id: string, name: string, spent_micro_usd: int, actions: int}>} $split who runs on the key, and who spent what on it this month
     * @return array<string, mixed>
     */
    public function toOperatorApi(\DateTimeImmutable $now, array $split): array
    {
        $utc = $now->setTimezone(new \DateTimeZone('UTC'));
        return [
            'object' => 'platform_ai',
            'enabled' => $this->enabled,
            'active' => $this->active(),
            'key' => ['set' => $this->keySet, 'set_at' => Time::api($this->keySetAt), 'set_by' => $this->keySetBy],
            'model' => $this->model,
            'provider' => $this->model === null ? null : OpenRouterModels::author($this->model),
            'monthly_cap_usd' => $this->capMicroUsd === null ? null : TenantAiSettings::usd($this->capMicroUsd),
            'tenant_monthly_cap_usd' => TenantAiSettings::usd($this->tenantCapMicroUsd),
            'zero_retention' => $this->zeroRetention,
            'region' => $this->region,
            'tenants_on_key' => $split['tenants_on_key'],
            'usage' => [
                'month' => $utc->format('Y-m'),
                'spent_usd' => TenantAiSettings::usd($this->spentIn($utc->format('Y-m'))),
                'renews_on' => $utc->modify('first day of next month')->format('Y-m-d'),
                'tenants' => array_map(static fn (array $t): array => [
                    'tenant_id' => $t['tenant_id'],
                    'name' => $t['name'],
                    'spent_usd' => TenantAiSettings::usd($t['spent_micro_usd']),
                    'actions' => $t['actions'],
                ], $split['tenants']),
            ],
            'status' => ['last_error' => $this->lastError, 'last_error_at' => Time::api($this->lastErrorAt)],
            'version' => $this->version,
            'updated_at' => $this->version === 0 ? null : Time::api($this->updatedAt),
            'updated_by' => $this->updatedBy,
        ];
    }
}
