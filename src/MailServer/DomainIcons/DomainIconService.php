<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\DomainIcons;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Fields;
use Mailkern\Kernel\Logger;
use Mailkern\Kernel\Time;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Shared\Crypto\Encryptor;
use Mailkern\Shared\RateLimit\RateLimiter;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * A tenant's domain icons from logo.dev (work item #1425, slice S1 of its plan): the opt-in, the tenant's own logo.dev
 * secret key and the monthly credit cap, set by its owners (domain_icons:read and :write), and the key for mk-mail's
 * lookups (S2) over the internal API.
 *
 * The key:
 * - is a secret key (sk_): logo.dev's fair use allows a server that stores logos only on its API. A publishable key
 *   (pk_) is refused with a sentence saying which one is needed. In the CDN test mode (source cdn_test, #1480: the
 *   owner's test with his own account; logo.dev's fair use does not allow it for a server) it is the other way round:
 *   only a publishable key, checked with one fetch of logo.dev's own logo from img.logo.dev.
 * - is checked with logo.dev's GET /v2/account (not billed) before it is kept; a key logo.dev refuses is not kept.
 *   The checks are counted per tenant and hour (KEY_CHECKS_PER_HOUR), so a form cannot be used to hammer logo.dev.
 * - is sealed with Encryptor for the tenant and the purpose logo_dev_key (context()), so a copy on another tenant's
 *   row does not open.
 * - is opened in one place only, keyForMailServer(), for mk-mail's internal call. It is never in an answer, the page,
 *   the audit, a log line or an exception's message; the answers say only whether one is set, since when and by whom.
 *
 * Without the switch on and a key, mk-mail gets no key, and nothing is sent to logo.dev.
 */
final class DomainIconService
{
    public const string PURPOSE = 'logo_dev_key';
    /** A secret key as logo.dev's dashboard shows it: sk_ and letters, digits, _ or -. */
    public const string KEY_PATTERN = '/\Ask_[A-Za-z0-9_-]{8,200}\z/';
    /** A publishable key, the only kind the CDN test mode takes (#1480): pk_ and letters, digits, _ or -. */
    public const string PUBLISHABLE_PATTERN = '/\Apk_[A-Za-z0-9_-]{8,200}\z/';
    /** The tenants mk-mail is given at most in one list (#1480). */
    public const int MAX_LISTED = 5000;
    /** The own domains of a tenant given with it at most: they are never looked up. */
    public const int MAX_OWN_DOMAINS = 2000;
    public const array PAUSE_REASONS = ['credits', 'cap', 'rate', 'backoff'];
    public const int MAX_CAP = 10_000_000;
    public const int KEY_CHECKS_PER_HOUR = 20;
    /** Reads of a tenant's key by mk-mail in an hour before a warning: a run is every 15 minutes. */
    public const int READS_PER_HOUR = 12;

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly TenantRepository $tenants,
        private readonly Encryptor $encryptor,
        private readonly AuditLog $audit,
        private readonly LogoDevAccount $logoDev,
        private readonly RateLimiter $limiter,
        private readonly Logger $log,
    ) {
    }

    public function get(Actor $actor, string $tenantPublicId): DomainIconSettings
    {
        return $this->forTenant($this->tenant($actor, $tenantPublicId, Scope::DOMAIN_ICONS_READ)->id);
    }

    public function forTenant(int $tenantId): DomainIconSettings
    {
        return DomainIconSettings::fromRow($this->db->row('SELECT * FROM tenant_domain_icons WHERE tenant_id = ?', [$tenantId]));
    }

    /**
     * Changes the switch, the cap and the key, each only when given, from the version the caller saw (If-Match; 0 for
     * a tenant that never saved it). A key given is checked with logo.dev first, and kept only when logo.dev takes it;
     * it replaces the one kept, and clears a refusal and a pause of the old one. What is the same as before changes
     * nothing and keeps the version. Each change is audited on its own, never with the key.
     *
     * @param array<string, mixed> $input enabled, monthly_credit_cap, key
     */
    public function update(Actor $actor, string $tenantPublicId, ?int $version, #[\SensitiveParameter] array $input): DomainIconSettings
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::DOMAIN_ICONS_WRITE);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag; "v0" when nothing was set yet) so a concurrent change is not overwritten.');
        }
        $before = $this->forTenant($tenant->id);
        $given = self::parse($input, $before);
        if ($tenant->isInactive()) {
            throw Failure::conflict('parent_deleted', 'The tenant is deleted. Restore it before changing its domain icons.');
        }
        $account = null;
        if (array_key_exists('key', $given)) {
            $account = ($given['source'] ?? $before->source) === DomainIconSettings::SOURCE_CDN_TEST
                ? $this->checkPublishable($tenant, $given['key'])
                : $this->check($tenant, $given['key']);
        }
        return $this->db->transaction(function () use ($actor, $tenant, $version, $given, $account): DomainIconSettings {
            // The tenant's row, not the setting's: there may be none yet, and two first saves must not both insert.
            $this->db->row('SELECT id FROM tenants WHERE id = ? FOR UPDATE', [$tenant->id]);
            $current = $this->forTenant($tenant->id);
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The domain icon setting changed since version $version; it is at version {$current->version}. Load it again.");
            }
            $set = [];
            $events = [];
            if (array_key_exists('enabled', $given) && $given['enabled'] !== $current->enabled) {
                $set['enabled'] = $given['enabled'] ? 1 : 0;
                $events[] = [$given['enabled'] ? 'domain_icons.enabled' : 'domain_icons.disabled', ['key_set' => $current->keySet || $account !== null]];
            }
            if (array_key_exists('source', $given) && $given['source'] !== $current->source) {
                $set['source'] = $given['source'];
                $events[] = ['domain_icons.source_changed', ['before' => $current->source, 'after' => $given['source']]];
            }
            if (array_key_exists('monthly_credit_cap', $given) && $given['monthly_credit_cap'] !== $current->monthlyCreditCap) {
                $set['monthly_credit_cap'] = $given['monthly_credit_cap'];
                $events[] = ['domain_icons.cap_changed', ['before' => $current->monthlyCreditCap, 'after' => $given['monthly_credit_cap']]];
            }
            if (array_key_exists('monthly_request_cap', $given) && $given['monthly_request_cap'] !== $current->monthlyRequestCap) {
                $set['monthly_request_cap'] = $given['monthly_request_cap'];
                $events[] = ['domain_icons.request_cap_changed', ['before' => $current->monthlyRequestCap, 'after' => $given['monthly_request_cap']]];
            }
            if ($account !== null) {
                $now = $this->db->now();
                $set += [
                    'key_sealed' => $this->encryptor->encrypt($given['key'], self::context($tenant->publicId)),
                    'key_set_at' => $now,
                    'key_set_by_label' => $actor->labelIn($tenant->id),
                    'key_refused_at' => null,
                    'paused_until' => null,
                    'paused_reason' => null,
                    'account_plan' => $account['plan'],
                    'account_credits_remaining' => $account['credits_remaining'],
                    'account_monthly_allowance' => $account['monthly_allowance'],
                    'account_renews_at' => $account['renews_at'],
                    // a publishable key has no account to ask about (#1480)
                    'account_checked_at' => ($given['source'] ?? $current->source) === DomainIconSettings::SOURCE_CDN_TEST ? null : $now,
                ];
                $events[] = [$current->keySet ? 'domain_icons.key_replaced' : 'domain_icons.key_set', ['plan' => $account['plan']]];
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
    }

    /**
     * Removes the kept key: the sealed value is deleted, and with it what logo.dev said of its account. The switch and
     * the cap stay; without a key nothing is looked up. No key kept is not an error and changes nothing.
     */
    public function deleteKey(Actor $actor, string $tenantPublicId): DomainIconSettings
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::DOMAIN_ICONS_WRITE);
        return $this->db->transaction(function () use ($actor, $tenant): DomainIconSettings {
            $this->db->row('SELECT id FROM tenants WHERE id = ? FOR UPDATE', [$tenant->id]);
            $current = $this->forTenant($tenant->id);
            if (!$current->keySet) {
                return $current;
            }
            $this->write($tenant->id, $actor, $current->version, [
                'key_sealed' => null, 'key_set_at' => null, 'key_set_by_label' => null, 'key_refused_at' => null,
                'account_plan' => null, 'account_credits_remaining' => null, 'account_monthly_allowance' => null, 'account_renews_at' => null, 'account_checked_at' => null,
                'paused_until' => null, 'paused_reason' => null,
            ]);
            $this->audit->record($actor, $tenant->id, 'domain_icons.key_removed', 'tenant', $tenant->publicId, ['was_enabled' => $current->enabled]);
            return $this->forTenant($tenant->id);
        });
    }

    /**
     * The tenant's logo.dev key, opened, for mk-mail's lookups (POST /internal/v1/domain-icons/{tenant}/key): the one
     * place it is opened. Only for a live, active tenant whose setting is active (switched on, a key logo.dev has not
     * refused); null otherwise, and for a sealed value that does not open. Not audited, as mk-mail asks at every run,
     * but each one handed over is logged at info with the tenant's public id and nothing else, and counted per tenant
     * and hour: the first read past READS_PER_HOUR logs a warning. Neither slows nor refuses the call.
     */
    public function keyForMailServer(string $tenantPublicId): ?string
    {
        $row = $this->db->row(
            'SELECT i.enabled, i.key_sealed, i.key_refused_at FROM tenant_domain_icons i JOIN tenants t ON t.id = i.tenant_id'
            . ' LEFT JOIN tenants p ON p.id = t.parent_tenant_id'
            . " WHERE t.public_id = ? AND t.deleted_at IS NULL AND t.status = 'active' AND (p.id IS NULL OR (p.deleted_at IS NULL AND p.status = 'active'))",
            [$tenantPublicId],
        );
        if ($row === null || !(bool) $row['enabled'] || $row['key_sealed'] === null || $row['key_refused_at'] !== null) {
            return null;
        }
        try {
            $key = $this->encryptor->decrypt((string) $row['key_sealed'], self::context($tenantPublicId));
        } catch (CryptoException) {
            $this->log->warning('domain icon key does not open', ['tenant' => $tenantPublicId]);
            return null;
        }
        $this->handedOver($tenantPublicId);
        return $key;
    }

    /** The context a tenant's key is sealed with: a copy on another tenant's row does not open. */
    public static function context(string $tenantPublicId): string
    {
        return "domain_icons:$tenantPublicId:" . self::PURPOSE;
    }

    /**
     * What logo.dev says of the key's account; a 422 under /key when it refuses the key, 503 when it cannot be asked.
     *
     * @return array{plan: ?string, credits_remaining: ?int, monthly_allowance: ?int, renews_at: ?string}
     */
    private function check(Tenant $tenant, #[\SensitiveParameter] string $key): array
    {
        try {
            [$ok, , $reset] = $this->limiter->hit("logo-dev-key-check:{$tenant->id}", self::KEY_CHECKS_PER_HOUR, 3600);
        } catch (\Throwable) {
            throw self::unavailable();
        }
        if (!$ok) {
            throw Failure::tooManyRequests('This tenant has checked as many logo.dev keys this hour as it may (' . self::KEY_CHECKS_PER_HOUR . '). Try again later.', $reset, 'key_check_limit');
        }
        try {
            ['status' => $status, 'body' => $body] = $this->logoDev->get($key);
        } catch (\RuntimeException) {
            throw self::unavailable();
        }
        if ($status === 401 || $status === 403) {
            throw Failure::field('/key', 'key_refused', "logo.dev does not take this key (it answered $status): it is wrong, disabled, or its account is suspended. Copy the secret key again from your logo.dev dashboard.");
        }
        $data = $body['data'] ?? null;
        if ($status !== 200 || !is_array($data) || ($data['object'] ?? null) !== 'account') {
            throw self::unavailable();
        }
        $credits = is_array($data['credits'] ?? null) ? $data['credits'] : [];
        $int = static fn (mixed $v): ?int => is_int($v) && $v >= -1_000_000_000 && $v <= 1_000_000_000 ? $v : null;
        $plan = $data['plan'] ?? null;
        $renews = is_string($credits['renews_at'] ?? null) ? Time::fromApi($credits['renews_at']) : null;
        return [
            'plan' => is_string($plan) && preg_match('/\A[a-z_]{1,20}\z/', $plan) === 1 ? $plan : null,
            'credits_remaining' => $int($credits['remaining'] ?? null),
            'monthly_allowance' => ($a = $int($credits['monthly_allowance'] ?? null)) !== null && $a >= 0 ? $a : null,
            'renews_at' => $renews,
        ];
    }

    /**
     * Checks a publishable key for the CDN test mode (#1480) with one fetch of a known domain from img.logo.dev: a
     * JPEG back is a key the CDN takes; 401 or 403 is a 422 under /key; anything else a 503. Counted with the secret
     * key checks.
     *
     * @return array{plan: null, credits_remaining: null, monthly_allowance: null, renews_at: null}
     */
    private function checkPublishable(Tenant $tenant, #[\SensitiveParameter] string $key): array
    {
        try {
            [$ok, , $reset] = $this->limiter->hit("logo-dev-key-check:{$tenant->id}", self::KEY_CHECKS_PER_HOUR, 3600);
        } catch (\Throwable) {
            throw self::unavailable();
        }
        if (!$ok) {
            throw Failure::tooManyRequests('This tenant has checked as many logo.dev keys this hour as it may (' . self::KEY_CHECKS_PER_HOUR . '). Try again later.', $reset, 'key_check_limit');
        }
        try {
            ['status' => $status, 'type' => $type] = $this->logoDev->checkPublishable($key);
        } catch (\RuntimeException) {
            throw self::unavailable();
        }
        if ($status === 401 || $status === 403) {
            throw Failure::field('/key', 'key_refused', "logo.dev's CDN does not take this key (it answered $status): it is wrong or disabled. Copy the publishable key again from your logo.dev dashboard.");
        }
        if ($status !== 200 || $type !== 'image/jpeg') {
            throw self::unavailable();
        }
        return ['plan' => null, 'credits_remaining' => null, 'monthly_allowance' => null, 'renews_at' => null];
    }

    /**
     * The tenants mk-mail looks icons up for now (GET /internal/v1/domain-icons/tenants, #1480): live and active, with
     * the setting on, a key logo.dev has not refused and a mail store. Never a key: mk-mail asks for it with the key
     * call when it runs. Each with its source, the cap and what was spent of it this month (credits for the API,
     * requests for the CDN test mode), a pause still running, and the tenant's own mail domains, which are never
     * looked up.
     *
     * @return list<array<string, mixed>>
     */
    public function tenantsForMailServer(): array
    {
        $rows = $this->db->rows(
            'SELECT t.id, t.public_id, t.mail_store_id, i.source, i.monthly_credit_cap, i.monthly_request_cap, i.credits_month, i.credits_spent, i.requests_month, i.requests_spent, i.paused_until, i.paused_reason'
            . ' FROM tenant_domain_icons i JOIN tenants t ON t.id = i.tenant_id LEFT JOIN tenants p ON p.id = t.parent_tenant_id'
            . " WHERE i.enabled = 1 AND i.key_sealed IS NOT NULL AND i.key_refused_at IS NULL AND t.mail_store_id IS NOT NULL AND t.deleted_at IS NULL AND t.status = 'active'"
            . " AND (p.id IS NULL OR (p.deleted_at IS NULL AND p.status = 'active'))"
            . ' ORDER BY t.id LIMIT ' . self::MAX_LISTED,
        );
        $now = $this->clock->now()->setTimezone(new \DateTimeZone('UTC'));
        $month = $now->format('Y-m');
        $out = [];
        foreach ($rows as $r) {
            $cdn = $r['source'] === DomainIconSettings::SOURCE_CDN_TEST;
            $paused = $r['paused_until'] !== null && new \DateTimeImmutable((string) $r['paused_until'], new \DateTimeZone('UTC')) > $now;
            $cap = $cdn ? $r['monthly_request_cap'] : $r['monthly_credit_cap'];
            $spent = $cdn
                ? ($r['requests_month'] === $month ? (int) $r['requests_spent'] : 0)
                : ($r['credits_month'] === $month ? (int) $r['credits_spent'] : 0);
            $out[] = [
                'tenant' => (string) $r['public_id'],
                'tenant_store_id' => (string) $r['mail_store_id'],
                'source' => $cdn ? DomainIconSettings::SOURCE_CDN_TEST : DomainIconSettings::SOURCE_API,
                'monthly_cap' => $cap === null ? null : (int) $cap,
                'spent_this_month' => $spent,
                'paused_until' => $paused ? Time::api((string) $r['paused_until']) : null,
                'paused_reason' => $paused ? $r['paused_reason'] : null,
                'own_domains' => array_map('strval', $this->db->column(
                    'SELECT domain FROM mail_domains WHERE tenant_id = ? AND deleted_at IS NULL ORDER BY domain LIMIT ' . self::MAX_OWN_DOMAINS,
                    [(int) $r['id']],
                )),
            ];
        }
        return $out;
    }

    /**
     * What a run of mk-mail's lookups found (POST /internal/v1/domain-icons/{tenant}/status, #1480): the counts, what
     * it spent (credits or CDN requests, by the tenant's source), a pause and why, a key logo.dev refused, and for the
     * API what /v2/account answered. It does not move the setting's version: an owner's edit is never refused for a
     * run. False for a tenant without the setting.
     *
     * @param array{icons_found: int, domains_without_logo: int, spent: int, key_refused: bool, paused_until: ?string, paused_reason: ?string, account: ?array{credits_remaining: ?int, monthly_allowance: ?int, renews_at: ?string}} $report
     */
    public function reportFromMailServer(string $tenantPublicId, array $report): bool
    {
        $tenant = $this->tenants->find($tenantPublicId);
        if ($tenant === null) {
            return false;
        }
        return $this->db->transaction(function () use ($tenant, $report): bool {
            $row = $this->db->row('SELECT source, credits_month, credits_spent, requests_month, requests_spent, key_refused_at FROM tenant_domain_icons WHERE tenant_id = ? FOR UPDATE', [$tenant->id]);
            if ($row === null) {
                return false;
            }
            $now = $this->db->now();
            $month = $this->clock->now()->setTimezone(new \DateTimeZone('UTC'))->format('Y-m');
            $cdn = $row['source'] === DomainIconSettings::SOURCE_CDN_TEST;
            [$monthColumn, $spentColumn] = $cdn ? ['requests_month', 'requests_spent'] : ['credits_month', 'credits_spent'];
            $spent = ($row[$monthColumn] === $month ? (int) $row[$spentColumn] : 0) + $report['spent'];
            $set = [
                'last_run_at' => $now,
                'icons_found' => $report['icons_found'],
                'domains_without_logo' => $report['domains_without_logo'],
                $monthColumn => $month,
                $spentColumn => min($spent, 4_000_000_000),
                'paused_until' => $report['paused_until'] === null ? null : Time::fromApi($report['paused_until']),
                'paused_reason' => $report['paused_until'] === null ? null : $report['paused_reason'],
            ];
            if ($report['key_refused'] && $row['key_refused_at'] === null) {
                $set['key_refused_at'] = $now;
                $this->log->warning('domain icon key refused by logo.dev', ['tenant' => $tenant->publicId, 'source' => $row['source']]);
            }
            if (!$cdn && $report['account'] !== null) {
                $set += [
                    'account_credits_remaining' => $report['account']['credits_remaining'],
                    'account_monthly_allowance' => $report['account']['monthly_allowance'],
                    'account_renews_at' => $report['account']['renews_at'] === null ? null : Time::fromApi($report['account']['renews_at']),
                    'account_checked_at' => $now,
                ];
            }
            $this->db->update('tenant_domain_icons', $set, ['tenant_id' => $tenant->id]);
            return true;
        });
    }

    /** @param array<string, mixed> $set */
    private function write(int $tenantId, Actor $actor, int $version, array $set): void
    {
        $set += ['version' => $version + 1, 'updated_at' => $this->db->now(), 'updated_by_label' => $actor->labelIn($tenantId)];
        if ($version === 0) {
            // the default cap only where the first save sets none: a cap given wins
            $this->db->insert('tenant_domain_icons', $set + ['tenant_id' => $tenantId, 'monthly_credit_cap' => DomainIconSettings::DEFAULT_CAP]);
        } else {
            $this->db->update('tenant_domain_icons', $set, ['tenant_id' => $tenantId]);
        }
    }

    /**
     * The fields of an update, checked; a 422 naming every field that is wrong. The key's own words are never in a
     * refusal.
     *
     * The key's kind follows the source the setting has after the update (#1480): a secret key (sk_) for the API, a
     * publishable key (pk_) for the CDN test mode. A change of source while a key is kept needs the key of the new
     * kind in the same update, as the one kept is of the other.
     *
     * @param array<string, mixed> $input
     * @return array{enabled?: bool, source?: string, monthly_credit_cap?: ?int, monthly_request_cap?: ?int, key?: string}
     */
    private static function parse(#[\SensitiveParameter] array $input, DomainIconSettings $current): array
    {
        $fields = (new Fields($input))->only(['enabled', 'source', 'monthly_credit_cap', 'monthly_request_cap', 'key'])->bool('enabled', 'enabled');
        $source = $current->source;
        if (array_key_exists('source', $input)) {
            if (is_string($input['source']) && in_array($input['source'], DomainIconSettings::SOURCES, true)) {
                $source = $input['source'];
                $fields->accept('source', $source);
            } else {
                $fields->error('source', 'enum', 'The source is api (logo.dev\'s API with the secret key) or cdn_test (the CDN with a publishable key, for a test only).');
            }
        }
        foreach (['monthly_credit_cap' => [2, 'The monthly credit cap is a whole number of credits from 2 (one logo) to ' . self::MAX_CAP . ', or empty for up to what logo.dev allows.'],
            'monthly_request_cap' => [1, 'The monthly request cap is a whole number of CDN requests from 1 to ' . self::MAX_CAP . ', or empty for up to what logo.dev allows.']] as $name => [$min, $message]) {
            if (array_key_exists($name, $input)) {
                $cap = $input[$name];
                if ($cap === null || (is_int($cap) && $cap >= $min && $cap <= self::MAX_CAP)) {
                    $fields->accept($name, $cap);
                } else {
                    $fields->error($name, 'range', $message);
                }
            }
        }
        $cdn = $source === DomainIconSettings::SOURCE_CDN_TEST;
        if (array_key_exists('key', $input)) {
            $key = is_string($input['key']) ? trim($input['key']) : null;
            if ($key === null || $key === '') {
                $fields->error('key', 'required', $cdn ? 'Paste your logo.dev publishable key, which starts with pk_.' : 'Paste your logo.dev secret key, which starts with sk_.');
            } elseif (!$cdn && str_starts_with($key, 'pk_')) {
                $fields->error('key', 'publishable_key', 'This is a publishable key (pk_), which is for showing logos in a browser. Mailkern stores the icons on its server, which logo.dev allows only with the secret key (sk_) from the same dashboard.');
            } elseif ($cdn && str_starts_with($key, 'sk_')) {
                $fields->error('key', 'secret_key', 'This is a secret key (sk_). The CDN test mode fetches from img.logo.dev, which takes the publishable key (pk_) from the same dashboard; switch the source to the API to use the secret key.');
            } elseif (preg_match($cdn ? self::PUBLISHABLE_PATTERN : self::KEY_PATTERN, $key) !== 1) {
                $fields->error('key', 'format', $cdn
                    ? 'This is not a logo.dev publishable key: it starts with pk_, followed by letters and digits.'
                    : 'This is not a logo.dev secret key: it starts with sk_, followed by letters and digits.');
            } else {
                $fields->accept('key', $key);
            }
        } elseif ($source !== $current->source && $current->keySet) {
            $fields->error('key', 'key_required', $cdn
                ? 'The key kept is a secret key for the API. Paste your publishable key (pk_) for the CDN test mode, or remove the key first.'
                : 'The key kept is a publishable key for the CDN test mode. Paste your secret key (sk_) for the API, or remove the key first.');
        }
        /** @var array{enabled?: bool, source?: string, monthly_credit_cap?: ?int, monthly_request_cap?: ?int, key?: string} */
        return $fields->done();
    }

    private static function unavailable(): Failure
    {
        return Failure::unavailable('logo_dev_unavailable', 'logo.dev could not be asked about the key now, so nothing was saved. Try again in a minute.');
    }

    /** The tenant in the path, if the actor reaches it (404 otherwise), and the scope there (403). */
    private function tenant(Actor $actor, string $tenantPublicId, string $scope): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        return $tenant;
    }

    /** A key handed to mk-mail: logged with the tenant only, and counted per hour, with a warning past READS_PER_HOUR. */
    private function handedOver(string $tenantPublicId): void
    {
        $this->log->info('domain icon key read', ['tenant' => $tenantPublicId]);
        try {
            $count = $this->limiter->count('domain-icon-key:' . $tenantPublicId, 3600, $this->clock->now()->getTimestamp());
        } catch (\Throwable $e) {
            $this->log->warning('domain icon key reads cannot be counted', ['tenant' => $tenantPublicId, 'error' => $e::class]);
            return;
        }
        if ($count === self::READS_PER_HOUR + 1) {
            $this->log->warning('domain icon key read more often than the lookups need', ['tenant' => $tenantPublicId, 'reads_this_hour' => $count, 'limit' => self::READS_PER_HOUR]);
        }
    }
}
