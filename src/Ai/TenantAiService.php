<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ai;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Fields;
use Mailkern\Shared\Crypto\TenantSecret;
use Mailkern\Shared\RateLimit\RateLimiter;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * A tenant's AI assist setting (work item #1465, slice S1 of plan #1433): its own OpenRouter key, the model, the monthly
 * cap, zero-retention providers only and the region, set by its owners (tenant_ai:read and :write).
 *
 * The platform operator's setting (#1880) is kept here too (operatorGet, operatorUpdate and operatorDeleteKey, platform
 * operators only): one OpenRouter key that serves every tenant without a key of its own, unless the tenant switched AI
 * assist off. AiSource decides which key a tenant runs on.
 *
 * A key:
 * - is checked with OpenRouter's GET /api/v1/key (free) before it is kept; a key OpenRouter refuses (401) is not kept.
 *   The checks are counted per tenant and hour (KEY_CHECKS_PER_HOUR), so a form cannot be used to hammer OpenRouter.
 * - is sealed with TenantSecret for the area tenant_ai, the tenant and the purpose openrouter_key, so a copy on another
 *   tenant's row does not open.
 * - is opened nowhere in S1: S2's AssistService is the one place that will. It is never in an answer, the page, the
 *   audit, a log line or an exception's message; the answers say only whether one is set, since when and by whom.
 * - is set only through the API and the page, never through MCP, which has tenant_ai.get only.
 *
 * The model must be one OpenRouter lists as a text model (OpenRouterModels). There is no default model (#1679): a key
 * saved without one is kept, but AI assist stays off until the tenant picks a model. The cap is required. Nothing in this class
 * sends mail text anywhere: the AI calls are S2's.
 */
final class TenantAiService
{
    public const string AREA = 'tenant_ai';
    public const string PURPOSE = 'openrouter_key';
    /** The platform's key (#1880) is sealed with this in the place of a tenant and a purpose of its own: neither key opens as the other. */
    public const string OPERATOR = 'platform';
    public const string OPERATOR_PURPOSE = 'openrouter_operator_key';
    public const int KEY_CHECKS_PER_HOUR = 20;
    /** The most tenants the operator's split of a month names. */
    public const int SPLIT_TENANTS = 100;
    /** The cap in US dollars: a whole number of cents from one cent to $100,000 a month. */
    public const int MAX_CAP_USD = 100_000;
    /** The longest key taken; OpenRouter's are about 70 characters. */
    public const int MAX_KEY_LENGTH = 300;

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly TenantRepository $tenants,
        private readonly TenantSecret $secrets,
        private readonly AuditLog $audit,
        private readonly OpenRouter $openRouter,
        private readonly OpenRouterModels $models,
        private readonly RateLimiter $limiter,
    ) {
    }

    /** @return array{0: TenantAiSettings, 1: array{spent_micro_usd: int, actions: int, platform_spent_micro_usd: int, platform_actions: int}} the setting and this month's use */
    public function get(Actor $actor, string $tenantPublicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::TENANT_AI_READ);
        return [$this->forTenant($tenant->id), $this->usage($tenant->id)];
    }

    public function forTenant(int $tenantId): TenantAiSettings
    {
        return TenantAiSettings::fromRow($this->db->row('SELECT * FROM tenant_ai_settings WHERE tenant_id = ?', [$tenantId]));
    }

    /**
     * What the tenant's calls spent in this calendar month (UTC): on its own key, and apart from it on the platform's
     * (#1884), since each cap counts its own key's spend.
     *
     * @return array{spent_micro_usd: int, actions: int, platform_spent_micro_usd: int, platform_actions: int}
     */
    public function usage(int $tenantId): array
    {
        $row = $this->db->row('SELECT spent_micro_usd, actions, platform_spent_micro_usd, platform_actions FROM tenant_ai_usage WHERE tenant_id = ? AND month = ?', [$tenantId, $this->month()]);
        $platform = ['platform_spent_micro_usd' => (int) ($row['platform_spent_micro_usd'] ?? 0), 'platform_actions' => (int) ($row['platform_actions'] ?? 0)];
        return [
            'spent_micro_usd' => (int) ($row['spent_micro_usd'] ?? 0) - $platform['platform_spent_micro_usd'],
            'actions' => (int) ($row['actions'] ?? 0) - $platform['platform_actions'],
        ] + $platform;
    }

    /**
     * The models a tenant can pick: OpenRouter's text models with their prices, kept for a day.
     *
     * @return list<array{id: string, name: string, provider: string, prompt_usd_per_million: float, completion_usd_per_million: float, context_length: ?int}>
     */
    public function models(Actor $actor, string $tenantPublicId): array
    {
        $this->tenant($actor, $tenantPublicId, Scope::TENANT_AI_READ);
        return $this->modelList();
    }

    /** @return list<array{id: string, name: string, provider: string, prompt_usd_per_million: float, completion_usd_per_million: float, context_length: ?int}> */
    private function modelList(): array
    {
        try {
            return $this->models->all();
        } catch (\RuntimeException) {
            throw self::unavailable('OpenRouter\'s model list could not be read now. Try again in a minute.');
        }
    }

    /**
     * Changes the tenant's switch (#1884: off is no AI on any key), the model, the cap, zero retention, the region and
     * the key, each only when given, from the version the
     * caller saw (If-Match; 0 for a tenant that never saved it). A key given is checked with OpenRouter first, and kept
     * only when OpenRouter takes it; it replaces the one kept, and clears a refusal or a credit error of the old one. A
     * model given is checked against OpenRouter's list, and a new one clears a "model no longer offered". What is the
     * same as before changes nothing and keeps the version. Each change is audited on its own, never with the key.
     *
     * @param array<string, mixed> $input enabled, model, monthly_cap_usd, zero_retention, region, key
     * @return array{0: TenantAiSettings, 1: array{spent_micro_usd: int, actions: int, platform_spent_micro_usd: int, platform_actions: int}, 2: array{limit_usd: ?float, limit_remaining_usd: ?float, limit_reset: ?string}|null}
     */
    public function update(Actor $actor, string $tenantPublicId, ?int $version, #[\SensitiveParameter] array $input): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::TENANT_AI_WRITE);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag; "v0" when nothing was set yet) so a concurrent change is not overwritten.');
        }
        $given = self::parse($input);
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore it before changing its AI assist.');
        }
        $before = $this->forTenant($tenant->id);
        if (array_key_exists('model', $given) && $given['model'] !== $before->model) {
            $this->checkModel($given['model']);
        }
        $check = array_key_exists('key', $given) ? $this->checkKey((string) $tenant->id, 'This tenant', $given['key']) : null;
        $settings = $this->db->transaction(function () use ($actor, $tenant, $version, $given, $check): TenantAiSettings {
            // The tenant's row, not the setting's: there may be none yet, and two first saves must not both insert.
            $this->db->row('SELECT id FROM tenants WHERE id = ? FOR UPDATE', [$tenant->id]);
            $current = $this->forTenant($tenant->id);
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The AI assist setting changed since version $version; it is at version {$current->version}. Load it again.");
            }
            $set = [];
            $events = [];
            if (array_key_exists('enabled', $given) && $given['enabled'] !== $current->enabled) {
                $set['enabled'] = $given['enabled'] ? 1 : 0;
                $events[] = [$given['enabled'] ? 'tenant_ai.enabled' : 'tenant_ai.disabled', ['enabled' => $given['enabled']]];
            }
            if (array_key_exists('model', $given) && $given['model'] !== $current->model) {
                $set['model'] = $given['model'];
                $events[] = ['tenant_ai.model_changed', ['before' => $current->model, 'after' => $given['model']]];
                if ($current->lastError === TenantAiSettings::ERROR_MODEL) {
                    $set += ['last_error' => null, 'last_error_at' => null];
                }
            }
            if (array_key_exists('cap_micro_usd', $given) && $given['cap_micro_usd'] !== $current->capMicroUsd) {
                $set['cap_micro_usd'] = $given['cap_micro_usd'];
                $events[] = ['tenant_ai.cap_changed', ['before_usd' => TenantAiSettings::usd($current->capMicroUsd), 'after_usd' => TenantAiSettings::usd($given['cap_micro_usd'])]];
            }
            if (array_key_exists('zero_retention', $given) && $given['zero_retention'] !== $current->zeroRetention) {
                $set['zero_retention'] = $given['zero_retention'] ? 1 : 0;
                $events[] = ['tenant_ai.zero_retention_changed', ['zero_retention' => $given['zero_retention']]];
            }
            if (array_key_exists('region', $given) && $given['region'] !== $current->region) {
                $set['region'] = $given['region'];
                $events[] = ['tenant_ai.region_changed', ['before' => $current->region, 'after' => $given['region']]];
            }
            if ($check !== null) {
                $set += [
                    'key_sealed' => $this->secrets->seal(self::AREA, $tenant->publicId, self::PURPOSE, $given['key']),
                    'key_set_at' => $this->db->now(),
                    'key_set_by_label' => $actor->labelIn($tenant->id),
                ];
                if (in_array($current->lastError, [TenantAiSettings::ERROR_KEY, TenantAiSettings::ERROR_CREDITS], true)) {
                    $set += ['last_error' => null, 'last_error_at' => null];
                }
                $events[] = [$current->keySet ? 'tenant_ai.key_replaced' : 'tenant_ai.key_set', ['key_limit_usd' => $check['limit_usd']]];
            }
            if ($set === []) {
                return $current;
            }
            $this->write($tenant->id, $actor, $version, $set);
            foreach ($events as [$action, $detail]) {
                $this->audit->record($actor, $tenant->id, $action, 'tenant', $tenant->publicId, $detail);
            }
            return $this->forTenant($tenant->id);
        });
        return [$settings, $this->usage($tenant->id), $check];
    }

    /**
     * Removes the kept key: the sealed value is deleted, and from their next session refresh AI assist is off for every
     * mailbox of the tenant, or runs on the platform's key when the operator set one (#1880, AiSource). The model, the cap and the rest stay. No key kept is not an error and changes nothing.
     *
     * Its users accepted a statement that named the organisation's own key and model, so each is shown the statement
     * again before the next use (#1884): what they accepted does not hold for the platform's key.
     *
     * @return array{0: TenantAiSettings, 1: array{spent_micro_usd: int, actions: int, platform_spent_micro_usd: int, platform_actions: int}}
     */
    public function deleteKey(Actor $actor, string $tenantPublicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::TENANT_AI_WRITE);
        $settings = $this->db->transaction(function () use ($actor, $tenant): TenantAiSettings {
            $this->db->row('SELECT id FROM tenants WHERE id = ? FOR UPDATE', [$tenant->id]);
            $current = $this->forTenant($tenant->id);
            if (!$current->keySet) {
                return $current;
            }
            $set = ['key_sealed' => null, 'key_set_at' => null, 'key_set_by_label' => null];
            if (in_array($current->lastError, [TenantAiSettings::ERROR_KEY, TenantAiSettings::ERROR_CREDITS], true)) {
                $set += ['last_error' => null, 'last_error_at' => null];
            }
            $this->write($tenant->id, $actor, $current->version, $set);
            $this->audit->record($actor, $tenant->id, 'tenant_ai.key_removed', 'tenant', $tenant->publicId, ['model' => $current->model, 'statements_to_show_again' => $this->showStatementAgain('tenant_id = ?', [$tenant->id])]);
            return $this->forTenant($tenant->id);
        });
        return [$settings, $this->usage($tenant->id)];
    }

    /**
     * Takes back that the statement was read, for the mailboxes $where names (#1884); how many had read it.
     *
     * @param list<mixed> $params
     */
    private function showStatementAgain(string $where, array $params = []): int
    {
        return $this->db->execute("UPDATE mailbox_ai_settings SET notice_seen_at = NULL WHERE notice_seen_at IS NOT NULL AND $where", $params);
    }

    /** The platform's setting for a tenant's answer: TenantAiSettings::toApi() shows only what concerns the tenant. */
    public function platform(): PlatformAiSettings
    {
        return $this->operatorSettings();
    }

    /** The platform's AI assist setting (#1880), for a platform operator. */
    public function operatorGet(Actor $actor): PlatformAiSettings
    {
        Access::requireOperator($actor);
        return $this->operatorSettings();
    }

    /**
     * Who runs on the platform's key, for a platform operator (#1884): how many live tenants have no key of their own
     * and did not switch AI assist off, and what each tenant spent on the key this month, the SPLIT_TENANTS that spent
     * most. An erased tenant's spend is in the month's total only.
     *
     * @return array{tenants_on_key: int, tenants: list<array{tenant_id: string, name: string, spent_micro_usd: int, actions: int}>}
     */
    public function operatorSplit(Actor $actor): array
    {
        Access::requireOperator($actor);
        $onKey = (int) $this->db->value(
            'SELECT COUNT(*) FROM tenants t LEFT JOIN tenant_ai_settings s ON s.tenant_id = t.id LEFT JOIN tenants p ON p.id = t.parent_tenant_id'
            . " WHERE t.deleted_at IS NULL AND t.status = 'active' AND (p.id IS NULL OR (p.deleted_at IS NULL AND p.status = 'active'))"
            . ' AND (s.tenant_id IS NULL OR (s.enabled = 1 AND s.key_sealed IS NULL))',
        );
        $rows = $this->db->rows(
            'SELECT t.public_id, t.name, u.platform_spent_micro_usd, u.platform_actions FROM tenant_ai_usage u JOIN tenants t ON t.id = u.tenant_id'
            . ' WHERE u.month = ? AND u.platform_actions > 0 ORDER BY u.platform_spent_micro_usd DESC, t.name, t.id LIMIT ' . self::SPLIT_TENANTS,
            [$this->month()],
        );
        return ['tenants_on_key' => $onKey, 'tenants' => array_map(static fn (array $r): array => [
            'tenant_id' => (string) $r['public_id'],
            'name' => (string) $r['name'],
            'spent_micro_usd' => (int) $r['platform_spent_micro_usd'],
            'actions' => (int) $r['platform_actions'],
        ], $rows)];
    }

    /**
     * The models the operator can pick: the list a tenant gets.
     *
     * @return list<array{id: string, name: string, provider: string, prompt_usd_per_million: float, completion_usd_per_million: float, context_length: ?int}>
     */
    public function operatorModels(Actor $actor): array
    {
        Access::requireOperator($actor);
        return $this->modelList();
    }

    /**
     * Changes the platform's switch, key, model, shared cap, ceiling per tenant, zero retention and region (#1880), each
     * only when given, platform operators only, as update() does a tenant's: from the version seen, the key checked with
     * OpenRouter first and sealed for the platform, the model checked against OpenRouter's list. Each change is audited
     * as platform_ai.* in the platform's log, never with the key. The key serves tenants once the setting is active():
     * the switch on, a key, a model and a shared cap.
     *
     * @param array<string, mixed> $input enabled, model, monthly_cap_usd, tenant_monthly_cap_usd, zero_retention, region, key
     */
    public function operatorUpdate(Actor $actor, ?int $version, #[\SensitiveParameter] array $input): PlatformAiSettings
    {
        Access::requireOperator($actor);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag; "v0" when nothing was set yet) so a concurrent change is not overwritten.');
        }
        $given = self::parse($input, true);
        if (array_key_exists('model', $given) && $given['model'] !== $this->operatorSettings()->model) {
            $this->checkModel($given['model']);
        }
        $check = array_key_exists('key', $given) ? $this->checkKey('operator', 'The platform', $given['key']) : null;
        return $this->db->transaction(function () use ($actor, $version, $given, $check): PlatformAiSettings {
            $current = $this->lockOperator();
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The platform's AI assist setting changed since version $version; it is at version {$current->version}. Load it again.");
            }
            $set = [];
            $events = [];
            if (array_key_exists('enabled', $given) && $given['enabled'] !== $current->enabled) {
                $set['enabled'] = $given['enabled'] ? 1 : 0;
                $events[] = [$given['enabled'] ? 'platform_ai.enabled' : 'platform_ai.disabled', ['enabled' => $given['enabled']]];
            }
            if (array_key_exists('model', $given) && $given['model'] !== $current->model) {
                $set['model'] = $given['model'];
                $events[] = ['platform_ai.model_changed', ['before' => $current->model, 'after' => $given['model']]];
                if ($current->lastError === TenantAiSettings::ERROR_MODEL) {
                    $set += ['last_error' => null, 'last_error_at' => null];
                }
            }
            if (array_key_exists('cap_micro_usd', $given) && $given['cap_micro_usd'] !== $current->capMicroUsd) {
                $set['cap_micro_usd'] = $given['cap_micro_usd'];
                $detail = ['before_usd' => $current->capMicroUsd === null ? null : TenantAiSettings::usd($current->capMicroUsd), 'after_usd' => TenantAiSettings::usd($given['cap_micro_usd'])];
                if ($current->capMicroUsd === null) {
                    // #1884: the first shared cap, which is never unset, so this runs once and before the key ever served
                    // anyone: a statement read in a tenant without a key was of a key the tenant had before
                    $detail['statements_to_show_again'] = $this->showStatementAgain('tenant_id NOT IN (SELECT tenant_id FROM tenant_ai_settings WHERE key_sealed IS NOT NULL)');
                }
                $events[] = ['platform_ai.cap_changed', $detail];
            }
            if (array_key_exists('tenant_cap_micro_usd', $given) && $given['tenant_cap_micro_usd'] !== $current->tenantCapMicroUsd) {
                $set['tenant_cap_micro_usd'] = $given['tenant_cap_micro_usd'];
                $events[] = ['platform_ai.tenant_cap_changed', ['before_usd' => TenantAiSettings::usd($current->tenantCapMicroUsd), 'after_usd' => TenantAiSettings::usd($given['tenant_cap_micro_usd'])]];
            }
            if (array_key_exists('zero_retention', $given) && $given['zero_retention'] !== $current->zeroRetention) {
                $set['zero_retention'] = $given['zero_retention'] ? 1 : 0;
                $events[] = ['platform_ai.zero_retention_changed', ['zero_retention' => $given['zero_retention']]];
            }
            if (array_key_exists('region', $given) && $given['region'] !== $current->region) {
                $set['region'] = $given['region'];
                $events[] = ['platform_ai.region_changed', ['before' => $current->region, 'after' => $given['region']]];
            }
            if ($check !== null) {
                $set += [
                    'key_sealed' => $this->secrets->seal(self::AREA, self::OPERATOR, self::OPERATOR_PURPOSE, $given['key']),
                    'key_set_at' => $this->db->now(),
                    'key_set_by_label' => $actor->labelIn(null),
                ];
                if (in_array($current->lastError, [TenantAiSettings::ERROR_KEY, TenantAiSettings::ERROR_CREDITS], true)) {
                    $set += ['last_error' => null, 'last_error_at' => null];
                }
                $events[] = [$current->keySet ? 'platform_ai.key_replaced' : 'platform_ai.key_set', ['key_limit_usd' => $check['limit_usd']]];
            }
            if ($set === []) {
                return $current;
            }
            $this->writeOperator($actor, $version, $set);
            foreach ($events as [$action, $detail]) {
                $this->audit->record($actor, null, $action, 'platform', 'ai', $detail);
            }
            return $this->operatorSettings();
        });
    }

    /**
     * Removes the platform's key (#1880): the sealed value is deleted, and the tenants without a key of their own have no
     * AI assist from their next session refresh. The rest stays. No key kept changes nothing.
     */
    public function operatorDeleteKey(Actor $actor): PlatformAiSettings
    {
        Access::requireOperator($actor);
        return $this->db->transaction(function () use ($actor): PlatformAiSettings {
            $current = $this->lockOperator();
            if (!$current->keySet) {
                return $current;
            }
            $set = ['key_sealed' => null, 'key_set_at' => null, 'key_set_by_label' => null];
            if (in_array($current->lastError, [TenantAiSettings::ERROR_KEY, TenantAiSettings::ERROR_CREDITS], true)) {
                $set += ['last_error' => null, 'last_error_at' => null];
            }
            $this->writeOperator($actor, $current->version, $set);
            $this->audit->record($actor, null, 'platform_ai.key_removed', 'platform', 'ai', ['was_enabled' => $current->enabled]);
            return $this->operatorSettings();
        });
    }

    private function operatorSettings(): PlatformAiSettings
    {
        return PlatformAiSettings::fromRow($this->db->row('SELECT * FROM platform_ai_settings WHERE id = 1'));
    }

    private function lockOperator(): PlatformAiSettings
    {
        $this->db->execute('INSERT IGNORE INTO platform_ai_settings (id) VALUES (1)');
        return PlatformAiSettings::fromRow($this->db->row('SELECT * FROM platform_ai_settings WHERE id = 1 FOR UPDATE'));
    }

    /** @param array<string, mixed> $set */
    private function writeOperator(Actor $actor, int $version, array $set): void
    {
        $this->db->update('platform_ai_settings', $set + ['version' => $version + 1, 'updated_at' => $this->db->now(), 'updated_by_label' => $actor->labelIn(null)], ['id' => 1]);
    }

    /**
     * What OpenRouter says of the key's own limit; a 422 under /key when it refuses the key, 503 when it cannot be asked.
     * $counter counts the checks of $who, a tenant or the platform.
     *
     * @return array{limit_usd: ?float, limit_remaining_usd: ?float, limit_reset: ?string}
     */
    private function checkKey(string $counter, string $who, #[\SensitiveParameter] string $key): array
    {
        try {
            [$ok, , $reset] = $this->limiter->hit("openrouter-key-check:$counter", self::KEY_CHECKS_PER_HOUR, 3600);
        } catch (\Throwable) {
            throw self::unavailable();
        }
        if (!$ok) {
            throw Failure::tooManyRequests($who . ' has checked as many OpenRouter keys this hour as it may (' . self::KEY_CHECKS_PER_HOUR . '). Try again later.', $reset, 'key_check_limit');
        }
        try {
            ['status' => $status, 'body' => $body] = $this->openRouter->key($key);
        } catch (\RuntimeException) {
            throw self::unavailable();
        }
        if ($status === 401) {
            throw Failure::field('/key', 'key_refused', 'OpenRouter refused this key: it is wrong, disabled or deleted. Copy the key again from your OpenRouter account (Settings, API keys).');
        }
        $data = $body['data'] ?? null;
        if ($status !== 200 || !is_array($data)) {
            throw self::unavailable();
        }
        $usd = static fn (mixed $v): ?float => (is_int($v) || is_float($v)) && $v >= 0 && $v < 1e9 ? round((float) $v, 6) : null;
        $limitReset = $data['limit_reset'] ?? null;
        return [
            'limit_usd' => $usd($data['limit'] ?? null),
            'limit_remaining_usd' => $usd($data['limit_remaining'] ?? null),
            'limit_reset' => is_string($limitReset) && preg_match('/\A[a-z]{1,20}\z/', $limitReset) === 1 ? $limitReset : null,
        ];
    }

    /** A 422 under /model when OpenRouter does not list it as a text model, 503 when its list cannot be read. */
    private function checkModel(string $model): void
    {
        try {
            $found = $this->models->find($model);
        } catch (\RuntimeException) {
            throw self::unavailable('OpenRouter\'s model list could not be read now, so the model could not be checked and nothing was saved. Try again in a minute.');
        }
        if ($found === null) {
            throw Failure::field('/model', 'model_unknown', "OpenRouter does not offer \"$model\" as a text model. Pick one from the list.");
        }
    }

    /** @param array<string, mixed> $set */
    private function write(int $tenantId, Actor $actor, int $version, array $set): void
    {
        $set += ['version' => $version + 1, 'updated_at' => $this->db->now(), 'updated_by_label' => $actor->labelIn($tenantId)];
        if ($version === 0) {
            // the defaults only where the first save sets none: what is given wins
            // and no model unless one is given (#1679): '' is "none picked yet", as the column is NOT NULL
            $this->db->insert('tenant_ai_settings', $set + ['tenant_id' => $tenantId, 'model' => '', 'cap_micro_usd' => TenantAiSettings::DEFAULT_CAP_MICRO_USD]);
        } else {
            $this->db->update('tenant_ai_settings', $set, ['tenant_id' => $tenantId]);
        }
    }

    /**
     * The fields of an update, checked; a 422 naming every field that is wrong. The key's own words are never in a
     * refusal. The platform's setting ($operator, #1880) takes the ceiling per tenant too.
     *
     * @param array<string, mixed> $input
     * @return array{enabled?: bool, model?: string, cap_micro_usd?: int, tenant_cap_micro_usd?: int, zero_retention?: bool, region?: string, key?: string}
     */
    private static function parse(#[\SensitiveParameter] array $input, bool $operator = false): array
    {
        $fields = (new Fields($input))->only(['enabled', 'model', 'monthly_cap_usd', 'zero_retention', 'region', 'key', ...($operator ? ['tenant_monthly_cap_usd'] : [])])
            ->bool('enabled', 'The switch')->bool('zero_retention', '"Zero-retention providers only"');
        if (array_key_exists('model', $input)) {
            $model = is_string($input['model']) ? trim($input['model']) : null;
            if ($model === null || $model === '') {
                $fields->error('model', 'required', 'Pick a model from OpenRouter\'s list.');
            } elseif (preg_match(OpenRouterModels::SLUG_PATTERN, $model) !== 1) {
                $fields->error('model', 'format', 'A model is named as OpenRouter names it: the maker, a slash and the model, such as mistralai/mistral-small-2603.');
            } else {
                $fields->accept('model', $model);
            }
        }
        foreach (['monthly_cap_usd' => 'cap_micro_usd'] + ($operator ? ['tenant_monthly_cap_usd' => 'tenant_cap_micro_usd'] : []) as $field => $column) {
            if (!array_key_exists($field, $input)) {
                continue;
            }
            $cap = $input[$field];
            $cents = is_int($cap) || is_float($cap) ? round((float) $cap * 100) : null;
            if ($cap === null) {
                $fields->error($field,'required', 'A monthly cap is required: the most AI assist may spend in a month, in US dollars, such as 10.');
            } elseif ($cents === null || !is_finite((float) $cap) || abs($cents - (float) $cap * 100) > 1e-6 || $cents < 1 || $cents > self::MAX_CAP_USD * 100) {
                $fields->error($field,'range', 'The monthly cap is an amount in US dollars from 0.01 to ' . number_format(self::MAX_CAP_USD, 0, '.', ',') . ', with at most two decimals.');
            } else {
                $fields->accept($column,(int) $cents * 10_000);
            }
        }
        if (array_key_exists('region', $input)) {
            if (is_string($input['region']) && in_array($input['region'], TenantAiSettings::REGIONS, true)) {
                $fields->accept('region', $input['region']);
            } else {
                $fields->error('region', 'enum', 'The region is global (openrouter.ai) or eu (eu.openrouter.ai, which needs OpenRouter\'s Business plan).');
            }
        }
        if (array_key_exists('key', $input)) {
            $key = is_string($input['key']) ? trim($input['key']) : null;
            if ($key === null || $key === '') {
                $fields->error('key', 'required', 'Paste your OpenRouter API key, which starts with sk-or-.');
            } elseif (strlen($key) < 10 || strlen($key) > self::MAX_KEY_LENGTH || preg_match('/\A[\x21-\x7e]+\z/', $key) !== 1) {
                $fields->error('key', 'format', 'This is not an OpenRouter API key: it starts with sk-or-, followed by letters and digits, with no spaces.');
            } else {
                $fields->accept('key', $key);
            }
        }
        $done = $fields->done();
        /** @var array{enabled?: bool, model?: string, cap_micro_usd?: int, tenant_cap_micro_usd?: int, zero_retention?: bool, region?: string, key?: string} */
        return array_intersect_key($done, ['enabled' => 1, 'model' => 1, 'cap_micro_usd' => 1, 'tenant_cap_micro_usd' => 1, 'zero_retention' => 1, 'region' => 1, 'key' => 1]);
    }

    private function month(): string
    {
        return $this->clock->now()->setTimezone(new \DateTimeZone('UTC'))->format('Y-m');
    }

    private static function unavailable(string $detail = 'OpenRouter could not be asked about the key now, so nothing was saved. Try again in a minute.'): Failure
    {
        return Failure::unavailable('openrouter_unavailable', $detail);
    }

    /** The tenant in the path, if the actor reaches it (404 otherwise), and the scope there (403). */
    private function tenant(Actor $actor, string $tenantPublicId, string $scope): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        return $tenant;
    }
}
