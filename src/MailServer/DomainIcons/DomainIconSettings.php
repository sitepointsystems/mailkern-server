<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\DomainIcons;

use Mailkern\Kernel\Time;

/**
 * A tenant's domain icon setting (work item #1425): the switch, where the icons come from (the source, #1480), whether a
 * logo.dev key is kept (never the key: this object does not hold it, sealed or open), the monthly caps, what logo.dev
 * said of the key's account, and the status mk-mail's lookups write (S2). Version 0 is a tenant that never saved it:
 * switched on (#2227), the API, no key, the default caps. On without a key of its own means the platform operator's
 * key while that is active, and otherwise no lookups (DomainIconSource).
 */
final readonly class DomainIconSettings
{
    /** The cap of a tenant that never set one: 400 credits, 200 logos, below the free plan's 500 a month. */
    public const int DEFAULT_CAP = 400;
    /** The CDN test mode's request cap of a tenant that never set one (#1480). */
    public const int DEFAULT_REQUEST_CAP = 5000;
    /** logo.dev's API with the secret key (sk_): the default, and the only source logo.dev's fair use allows a server. */
    public const string SOURCE_API = 'api';
    /** img.logo.dev with a publishable key (pk_): a test with the tenant's own account only (#1480). */
    public const string SOURCE_CDN_TEST = 'cdn_test';
    public const array SOURCES = [self::SOURCE_API, self::SOURCE_CDN_TEST];

    /**
     * @param array{plan: ?string, credits_remaining: ?int, monthly_allowance: ?int, renews_at: ?string, checked_at: ?string}|null $account
     * @param array{last_run_at: ?string, icons_found: int, domains_without_logo: int, credits_month: ?string, credits_spent: int, requests_month: ?string, requests_spent: int, paused_until: ?string, paused_reason: ?string} $status
     */
    public function __construct(
        /** the switch: on until an owner turns it off (#2227); the operator's own starts off (operatorFromRow) */
        public bool $enabled = true,
        public bool $keySet = false,
        public ?string $keySetAt = null,
        public ?string $keySetBy = null,
        public ?string $keyRefusedAt = null,
        public ?int $monthlyCreditCap = self::DEFAULT_CAP,
        public ?array $account = null,
        public array $status = ['last_run_at' => null, 'icons_found' => 0, 'domains_without_logo' => 0, 'credits_month' => null, 'credits_spent' => 0, 'requests_month' => null, 'requests_spent' => 0, 'paused_until' => null, 'paused_reason' => null],
        public int $version = 0,
        public ?string $updatedAt = null,
        public ?string $updatedBy = null,
        public string $source = self::SOURCE_API,
        public ?int $monthlyRequestCap = self::DEFAULT_REQUEST_CAP,
        /** @var list<string> the tenant's own "never look up" list (#1492): plain host names, never sent to logo.dev */
        public array $neverLookUp = [],
        /** Whether the tenant's lookups run on the platform operator's key and its shared store (#1498) */
        public bool $sharedAccount = false,
    ) {
    }

    /** This setting, saying whether the tenant runs on the operator key (#1498). */
    public function withSharedAccount(bool $shared): self
    {
        return new self($this->enabled, $this->keySet, $this->keySetAt, $this->keySetBy, $this->keyRefusedAt, $this->monthlyCreditCap,
            $this->account, $this->status, $this->version, $this->updatedAt, $this->updatedBy, $this->source, $this->monthlyRequestCap,
            $this->neverLookUp, $shared);
    }

    /** @param array<string, mixed>|null $row a row of tenant_domain_icons; key_sealed is only looked at for whether it is there */
    public static function fromRow(?array $row): self
    {
        if ($row === null) {
            return new self();
        }
        $int = static fn (mixed $v): ?int => $v === null ? null : (int) $v;
        $text = static fn (mixed $v): ?string => $v === null ? null : (string) $v;
        $source = (string) ($row['source'] ?? self::SOURCE_API);
        return new self(
            enabled: (bool) $row['enabled'],
            keySet: $row['key_sealed'] !== null && $row['key_sealed'] !== '',
            keySetAt: $text($row['key_set_at']),
            keySetBy: $text($row['key_set_by_label']),
            keyRefusedAt: $text($row['key_refused_at']),
            monthlyCreditCap: $int($row['monthly_credit_cap']),
            account: $row['account_checked_at'] === null ? null : [
                'plan' => $text($row['account_plan']),
                'credits_remaining' => $int($row['account_credits_remaining']),
                'monthly_allowance' => $int($row['account_monthly_allowance']),
                'renews_at' => $text($row['account_renews_at']),
                'checked_at' => $text($row['account_checked_at']),
            ],
            status: [
                'last_run_at' => $text($row['last_run_at']),
                'icons_found' => (int) $row['icons_found'],
                'domains_without_logo' => (int) $row['domains_without_logo'],
                'credits_month' => $text($row['credits_month']),
                'credits_spent' => (int) $row['credits_spent'],
                'requests_month' => $text($row['requests_month'] ?? null),
                'requests_spent' => (int) ($row['requests_spent'] ?? 0),
                'paused_until' => $text($row['paused_until']),
                'paused_reason' => $text($row['paused_reason']),
            ],
            version: (int) $row['version'],
            // version 0: nobody saved it, a run's status made the row (#2227)
            updatedAt: (int) $row['version'] === 0 ? null : (string) $row['updated_at'],
            updatedBy: (int) $row['version'] === 0 ? null : (string) $row['updated_by_label'],
            source: in_array($source, self::SOURCES, true) ? $source : self::SOURCE_API,
            monthlyRequestCap: array_key_exists('monthly_request_cap', $row) ? $int($row['monthly_request_cap']) : self::DEFAULT_REQUEST_CAP,
            neverLookUp: self::lines($row['never_look_up'] ?? null),
        );
    }

    /**
     * The platform operator's setting (#1498), off until an operator turns it on.
     *
     * @param array<string, mixed>|null $row the row of platform_domain_icons
     */
    public static function operatorFromRow(?array $row): self
    {
        return $row === null ? new self(enabled: false) : self::fromRow($row);
    }

    /**
     * The never look up list as it is kept (#1492): one name a line; NULL is none.
     *
     * @return list<string>
     */
    public static function lines(mixed $stored): array
    {
        if ($stored === null) {
            return [];
        }
        return array_values(array_filter(explode("\n", (string) $stored), static fn (string $d): bool => $d !== ''));
    }

    /** Whether lookups run on this setting's own key: switched on, with a key logo.dev has not refused. */
    public function active(): bool
    {
        return $this->enabled && $this->keySet && $this->keyRefusedAt === null;
    }

    public function cdnTest(): bool
    {
        return $this->source === self::SOURCE_CDN_TEST;
    }

    /**
     * What platform_domain_icons.* answer for the operator key (#1498): as toApi() without a tenant, with how many
     * tenants it serves. The key is only "set" or not.
     *
     * @return array<string, mixed>
     */
    public function toOperatorApi(int $tenantsOnKey, \DateTimeImmutable $now): array
    {
        $api = $this->toApi('', $now);
        unset($api['tenant_id'], $api['never_look_up'], $api['shared_account']);
        $api['object'] = 'platform_domain_icons';
        $api['tenants_on_key'] = $tenantsOnKey;
        return $api;
    }

    /**
     * What the API answers. The key is only "set" or not, with when and by whom: never its value or a part of it.
     *
     * @return array<string, mixed>
     */
    public function toApi(string $tenantPublicId, \DateTimeImmutable $now): array
    {
        $month = $now->setTimezone(new \DateTimeZone('UTC'))->format('Y-m');
        $paused = $this->status['paused_until'] !== null && new \DateTimeImmutable($this->status['paused_until'], new \DateTimeZone('UTC')) > $now;
        return [
            'object' => 'domain_icons',
            'tenant_id' => $tenantPublicId,
            'enabled' => $this->enabled,
            'active' => $this->active(),
            'shared_account' => $this->sharedAccount,
            'source' => $this->source,
            'key' => [
                'set' => $this->keySet,
                'set_at' => Time::api($this->keySetAt),
                'set_by' => $this->keySetBy,
                'refused_at' => Time::api($this->keyRefusedAt),
            ],
            'monthly_credit_cap' => $this->monthlyCreditCap,
            'monthly_request_cap' => $this->monthlyRequestCap,
            'never_look_up' => $this->neverLookUp,
            'account' => $this->account === null ? null : [
                'plan' => $this->account['plan'],
                'credits_remaining' => $this->account['credits_remaining'],
                'monthly_allowance' => $this->account['monthly_allowance'],
                'renews_at' => Time::api($this->account['renews_at']),
                'checked_at' => Time::api($this->account['checked_at']),
            ],
            'status' => [
                'last_run_at' => Time::api($this->status['last_run_at']),
                'icons_found' => $this->status['icons_found'],
                'domains_without_logo' => $this->status['domains_without_logo'],
                'credits_spent_this_month' => $this->status['credits_month'] === $month ? $this->status['credits_spent'] : 0,
                'requests_this_month' => $this->status['requests_month'] === $month ? $this->status['requests_spent'] : 0,
                'paused_until' => $paused ? Time::api($this->status['paused_until']) : null,
                'paused_reason' => $paused ? $this->status['paused_reason'] : null,
            ],
            'version' => $this->version,
            'updated_at' => Time::api($this->updatedAt),
            'updated_by' => $this->updatedBy,
        ];
    }
}
