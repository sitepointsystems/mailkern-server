<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ai;

use Mailkern\Db\Connection;

/**
 * Whose OpenRouter key and settings a tenant's AI assist runs on (work item #1880), decided in this one place for the
 * calls (AssistService), the JMAP capability and the mailbox's page:
 * 1. a tenant that switched AI assist off has none, on any key;
 * 2. a tenant with a key of its own runs on that key, with its own model, cap and privacy choices. It is never moved
 *    onto the platform's key: not without a model, not over its cap, not with a key OpenRouter refuses;
 * 3. a tenant without one runs on the platform operator's key while that is active (PlatformAiSettings::active());
 * 4. otherwise there is no AI.
 *
 * The sealed key is carried for AssistService, the one place that opens it.
 */
final readonly class AiSource
{
    /**
     * @param ?string $unavailable the sentence saying why there is no AI, or null when there is
     * @param int $tenantCapMicroUsd the most the tenant may spend in a month on this key
     * @param ?PlatformAiSettings $platform the operator's setting when the key is the platform's, null when it is the tenant's own
     */
    private function __construct(
        public ?string $unavailable,
        public string $model = '',
        public bool $zeroRetention = true,
        public string $region = TenantAiSettings::REGION_GLOBAL,
        public int $tenantCapMicroUsd = 0,
        public string $keySealed = '',
        public ?PlatformAiSettings $platform = null,
    ) {
    }

    public const string BY_TENANT = 'tenant';
    public const string BY_PLATFORM = 'platform';

    /** Whose key a tenant's AI assist runs on, as its page and API say it: BY_TENANT, BY_PLATFORM, or null for no AI. */
    public static function providedBy(TenantAiSettings $own, PlatformAiSettings $platform): ?string
    {
        return match (true) {
            !$own->enabled => null,
            $own->keySet => $own->model === null ? null : self::BY_TENANT,
            default => $platform->active() ? self::BY_PLATFORM : null,
        };
    }

    public static function forTenant(Connection $db, int $tenantId): self
    {
        $row = $db->row('SELECT * FROM tenant_ai_settings WHERE tenant_id = ?', [$tenantId]);
        $own = TenantAiSettings::fromRow($row);
        if (!$own->enabled) {
            return new self('AI assist is switched off for your organisation.');
        }
        if ($own->keySet) {
            return $own->model === null
                ? new self('AI assist is not set up for your organisation: an owner must pick a model on the AI assist page.')
                : new self(null, $own->model,$own->zeroRetention, $own->region, $own->capMicroUsd, (string) ($row['key_sealed'] ?? ''));
        }
        $row = $db->row('SELECT * FROM platform_ai_settings WHERE id = 1');
        $platform = PlatformAiSettings::fromRow($row);
        if (self::providedBy($own, $platform) === null) {
            return new self('AI assist is not set up for your organisation: an owner can add an OpenRouter key on the AI assist page.');
        }
        return new self(null, (string) $platform->model, $platform->zeroRetention, $platform->region, $platform->tenantCapMicroUsd, (string) ($row['key_sealed'] ?? ''), $platform);
    }

    public function on(): bool
    {
        return $this->unavailable === null;
    }
}
