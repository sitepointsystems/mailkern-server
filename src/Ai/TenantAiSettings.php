<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ai;

use Mailkern\Kernel\Time;

/**
 * A tenant's AI assist setting (work item #1465, plan #1433 3.2): whether an OpenRouter key is kept (never the key: this
 * object does not hold it, sealed or open), the model, the monthly cap, the privacy choices and the status. Version 0
 * is a tenant that never saved it: no key, no model, $10 a month, zero-retention providers only, global.
 *
 * There is no default model (#1679): a model picked for the tenant can stop answering, and then every AI action fails.
 * The tenant picks one itself; until it has, the row's model is '' (the column is NOT NULL) and $model is null here.
 * The tenant's own key serves its mailboxes only with a model picked. Without a key of its own the tenant runs on
 * the platform's, when the operator set one (#1880, AiSource).
 */
final readonly class TenantAiSettings
{
    /** Decision 7 of the plan: $10, in millionths of a dollar. */
    public const int DEFAULT_CAP_MICRO_USD = 10_000_000;
    public const string REGION_GLOBAL = 'global';
    public const string REGION_EU = 'eu';
    public const array REGIONS = [self::REGION_GLOBAL, self::REGION_EU];
    /**
     * The errors of a call that need an admin and mark the status (plan 3.3): the key refused, OpenRouter's credits used
     * up, the model no longer offered. S2 writes them.
     */
    public const string ERROR_KEY = 'providerKey';
    public const string ERROR_CREDITS = 'providerCredits';
    public const string ERROR_MODEL = 'modelUnavailable';
    public const array ERRORS = [self::ERROR_KEY, self::ERROR_CREDITS, self::ERROR_MODEL];

    public function __construct(
        public bool $keySet = false,
        public ?string $keySetAt = null,
        public ?string $keySetBy = null,
        public ?string $model = null,
        public int $capMicroUsd = self::DEFAULT_CAP_MICRO_USD,
        public bool $zeroRetention = true,
        public string $region = self::REGION_GLOBAL,
        public ?string $lastError = null,
        public ?string $lastErrorAt = null,
        public int $version = 0,
        public ?string $updatedAt = null,
        public ?string $updatedBy = null,
        /** the tenant's switch (#1880): off means no AI for it, on its own key or the platform's */
        public bool $enabled = true,
    ) {
    }

    /** @param array<string, mixed>|null $row a row of tenant_ai_settings; key_sealed is only looked at for whether it is there */
    public static function fromRow(?array $row): self
    {
        if ($row === null) {
            return new self();
        }
        $text = static fn (mixed $v): ?string => $v === null ? null : (string) $v;
        $region = (string) $row['region'];
        $error = $text($row['last_error']);
        return new self(
            keySet: $row['key_sealed'] !== null && $row['key_sealed'] !== '',
            keySetAt: $text($row['key_set_at']),
            keySetBy: $text($row['key_set_by_label']),
            model: (string) $row['model'] === '' ? null : (string) $row['model'],
            capMicroUsd: (int) $row['cap_micro_usd'],
            zeroRetention: (bool) $row['zero_retention'],
            region: in_array($region, self::REGIONS, true) ? $region : self::REGION_GLOBAL,
            lastError: in_array($error, self::ERRORS, true) ? $error : null,
            lastErrorAt: in_array($error, self::ERRORS, true) ? $text($row['last_error_at']) : null,
            version: (int) $row['version'],
            updatedAt: (string) $row['updated_at'],
            updatedBy: (string) $row['updated_by_label'],
            enabled: (bool) $row['enabled'],
        );
    }

    /** The page's statement for a tenant on the platform's key (#1884): the operator chose the model and pays. */
    public static function platformStatement(string $provider, bool $zeroRetention): string
    {
        return 'When someone in your organisation uses AI assist, Mailkern sends the text they selected or the message they opened, with their instruction, to OpenRouter (USA), which passes it to the model\'s provider (' . $provider . ') to produce the answer. '
            . 'Nothing is sent in the background. ' . ($zeroRetention ? 'The operator of this mail service lets only providers that keep nothing answer, so the provider does not store it. ' : '')
            . 'OpenRouter logs the time, the model and the size, not the text. Mailkern stores no text: only who used which action, when, and how many characters. '
            . 'The operator of this mail service chose the model and pays for each use. OpenRouter\'s terms and privacy policy apply.';
    }

    /**
     * The plain statement of what is sent where (plan 3.2), for the page of a tenant with, or still without, a key of its
     * own. $provider is the chosen model's maker.
     */
    public static function statement(string $provider): string
    {
        return 'When someone in your organisation uses AI assist, Mailkern sends the text they selected or the message they opened, with their instruction, to OpenRouter (USA), which passes it to the model\'s provider (' . $provider . ') to produce the answer. '
            . 'Nothing is sent in the background. With "zero-retention providers only" on, the provider does not store it. OpenRouter logs the time, the model and the size, not the text. '
            . 'Mailkern stores no text: only who used which action, when, and how many characters. Your organisation pays OpenRouter for each use through your own key. OpenRouter\'s terms and privacy policy apply.';
    }

    /**
     * The same statement as each mailbox user reads it before the first use (#1467, plan 3.4 and decision 12), in the
     * JMAP capability: what is sent where when they press an AI button, and that they can turn it off. On the platform's
     * key ($platform, #1880) its operator, not the organisation, chose the providers and the model, and pays.
     */
    public static function userStatement(string $provider, bool $zeroRetention, bool $platform = false): string
    {
        $who = $platform ? 'The operator of this mail service' : 'Your organisation';
        return 'When you use AI assist, Mailkern sends the text you selected or the message you opened, with your instruction, to OpenRouter (USA), which passes it to the model\'s provider (' . $provider . ') to produce the answer. '
            . ($zeroRetention ? $who . ' lets only providers that keep nothing answer, so the provider does not store it. ' : '')
            . 'Nothing is sent in the background, and nothing is sent before you press a button. ' . $who . ' chose the model and pays for each use. Mailkern stores no text: only that you used an action, when, and how many characters. '
            . 'Each answer may contain errors, and nothing is changed until you choose Replace or Use this. You can turn AI assist off for yourself under Settings, AI assist.';
    }

    public static function usd(int $micro): float
    {
        return round($micro / 1_000_000, 6);
    }

    /**
     * What the API answers. The key is only "set" or not, with when and by whom: never its value or a part of it.
     * $usage is this month's use, the tenant's own key apart from the platform's, since each cap counts its own key's
     * spend; $platform the operator's setting, of which the answer says only what concerns the tenant; $keyCheck what OpenRouter said of a key checked in this very call.
     *
     * @param array{spent_micro_usd: int, actions: int, platform_spent_micro_usd: int, platform_actions: int} $usage
     * @param array{limit_usd: ?float, limit_remaining_usd: ?float, limit_reset: ?string}|null $keyCheck
     * @return array<string, mixed>
     */
    public function toApi(string $tenantPublicId, \DateTimeImmutable $now, array $usage, PlatformAiSettings $platform, ?array $keyCheck = null): array
    {
        $utc = $now->setTimezone(new \DateTimeZone('UTC'));
        $by = AiSource::providedBy($this, $platform);
        $active = $platform->active();
        return [
            'object' => 'tenant_ai',
            'tenant_id' => $tenantPublicId,
            'key' => [
                'set' => $this->keySet,
                'set_at' => Time::api($this->keySetAt),
                'set_by' => $this->keySetBy,
            ],
            'key_check' => $keyCheck,
            'enabled' => $this->enabled,
            'on' => $by !== null,
            'provided_by' => $by,
            'model' => $this->model,
            'provider' => $this->model === null ? null : OpenRouterModels::author($this->model),
            'monthly_cap_usd' => self::usd($this->capMicroUsd),
            'zero_retention' => $this->zeroRetention,
            'region' => $this->region,
            'usage' => [
                'month' => $utc->format('Y-m'),
                'spent_usd' => self::usd($usage['spent_micro_usd']),
                'actions' => $usage['actions'],
                'renews_on' => $utc->modify('first day of next month')->format('Y-m-d'),
            ],
            'platform' => [
                'available' => $active,
                'model' => $active ? $platform->model : null,
                'provider' => $active ? OpenRouterModels::author((string) $platform->model) : null,
                'monthly_cap_usd' => $active ? self::usd($platform->tenantCapMicroUsd) : null,
                'zero_retention' => $active ? $platform->zeroRetention : null,
                'region' => $active ? $platform->region : null,
                'spent_usd' => self::usd($usage['platform_spent_micro_usd']),
                'actions' => $usage['platform_actions'],
            ],
            'status' => [
                'last_error' => $this->lastError,
                'last_error_at' => Time::api($this->lastErrorAt),
            ],
            'version' => $this->version,
            'updated_at' => Time::api($this->updatedAt),
            'updated_by' => $this->updatedBy,
        ];
    }
}
