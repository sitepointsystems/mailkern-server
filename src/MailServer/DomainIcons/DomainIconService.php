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
use Mailkern\MailServer\MailboxData;
use Mailkern\MailServer\MailServerUnavailable;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Shared\Crypto\TenantSecret;
use Mailkern\Shared\RateLimit\RateLimiter;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * A tenant's domain icons from logo.dev (work item #1425, slice S1 of its plan): the switch, the tenant's own logo.dev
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
 * - is sealed with the shared TenantSecret for the area domain_icons, the tenant and the purpose logo_dev_key
 *   (context(); #1465 moved it there with the context unchanged), so a copy on another tenant's row does not open.
 * - is opened in one place only, keyForMailServer(), for mk-mail's internal call. It is never in an answer, the page,
 *   the audit, a log line or an exception's message; the answers say only whether one is set, since when and by whom.
 *
 * With the switch off, or without a key to run on, mk-mail gets no key, and nothing is sent to logo.dev.
 *
 * The operator key (#1498, one icon store per logo.dev account): a platform operator may set one server-wide logo.dev
 * key on the platform's Domain icons page (platform_domain_icons.*), sealed for the platform with the purpose
 * logo_dev_operator_key, with its own switch, source and caps. Every tenant without a key of its own then runs on it,
 * one that never chose too (#2227), sharing one icon store, one cap and one cost. A tenant with its own key keeps its
 * own store. A tenant that turned the switch off is on neither: nothing is sent for it. DomainIconSource decides it.
 */
final class DomainIconService
{
    public const string AREA = 'domain_icons';
    public const string PURPOSE = 'logo_dev_key';
    /**
     * The operator key (#1498): sealed for the area domain_icons, in the place of a tenant the platform (no tenant's
     * public id has this form), and the purpose logo_dev_operator_key, so neither a tenant's key nor the operator's
     * opens as the other.
     */
    public const string OPERATOR = 'platform';
    public const string OPERATOR_PURPOSE = 'logo_dev_operator_key';
    /** A secret key as logo.dev's dashboard shows it: sk_ and letters, digits, _ or -. */
    public const string KEY_PATTERN = '/\Ask_[A-Za-z0-9_-]{8,200}\z/';
    /** A publishable key, the only kind the CDN test mode takes (#1480): pk_ and letters, digits, _ or -. */
    public const string PUBLISHABLE_PATTERN = '/\Apk_[A-Za-z0-9_-]{8,200}\z/';
    /** The tenants mk-mail is given at most in one list (#1480). */
    public const int MAX_LISTED = 5000;
    /** The own domains of a tenant given with it at most: they are never looked up. */
    public const int MAX_OWN_DOMAINS = 2000;
    /** The most domains on a tenant's own never look up list (#1492). */
    public const int MAX_NEVER_LOOK_UP = 500;
    public const array PAUSE_REASONS = ['credits', 'cap', 'rate', 'backoff'];
    public const int MAX_CAP = 10_000_000;
    public const int KEY_CHECKS_PER_HOUR = 20;
    /** Reads of a tenant's key by mk-mail in an hour before a warning: a run is every 15 minutes. */
    public const int READS_PER_HOUR = 12;
    /** mk-mail's call that removes a tenant's icons (#1495), under /internal/v1/. */
    public const string REMOVE_CALL = 'domain-icons/remove';

    public function __construct(
        private readonly Connection $db,
        private readonly Clock $clock,
        private readonly TenantRepository $tenants,
        private readonly TenantSecret $secrets,
        private readonly AuditLog $audit,
        private readonly LogoDevAccount $logoDev,
        private readonly RateLimiter $limiter,
        private readonly Logger $log,
        // mk-mail's internal API, for Remove icons (#1495); null without MAILSERVER_URL and its token
        private readonly ?MailboxData $mail = null,
    ) {
    }

    public function get(Actor $actor, string $tenantPublicId): DomainIconSettings
    {
        return $this->shown($this->tenant($actor, $tenantPublicId, Scope::DOMAIN_ICONS_READ)->id);
    }

    /** A tenant's setting as it is answered: saying whether it runs on the operator key (#1498, DomainIconSource). */
    private function shown(int $tenantId): DomainIconSettings
    {
        $settings = $this->forTenant($tenantId);
        return $settings->withSharedAccount(DomainIconSource::of($settings, $this->operatorSettings()) === DomainIconSource::BY_OPERATOR);
    }

    /** The platform operator's domain icon setting (#1498): the operator key, its caps and its status. */
    public function operatorSettings(): DomainIconSettings
    {
        return DomainIconSettings::operatorFromRow($this->db->row('SELECT * FROM platform_domain_icons WHERE id = 1'));
    }

    /** The live tenants with a mail store that the operator key serves while it is active, those that never chose too (#2227). */
    public function tenantsOnOperatorKey(): int
    {
        return (int) $this->db->value(
            'SELECT COUNT(*) FROM tenants t LEFT JOIN tenant_domain_icons i ON i.tenant_id = t.id LEFT JOIN tenants p ON p.id = t.parent_tenant_id'
            . ' WHERE ' . DomainIconSource::OPERATOR_SQL . " AND t.mail_store_id IS NOT NULL AND t.deleted_at IS NULL AND t.status = 'active'"
            . " AND (p.id IS NULL OR (p.deleted_at IS NULL AND p.status = 'active'))",
        );
    }

    /** The operator key's setting, for a platform operator (platform_domain_icons.get). */
    public function operatorGet(Actor $actor): DomainIconSettings
    {
        Access::requireOperator($actor);
        return $this->operatorSettings();
    }

    /**
     * Changes the operator key's switch, source, caps and key (platform_domain_icons.update, #1498), platform operators
     * only, as update() does a tenant's: from the version seen, the key checked with logo.dev first and sealed for the
     * platform with the purpose logo_dev_operator_key, each change audited as platform_domain_icons.* without the key.
     * There is no never look up list here: each tenant on the key keeps its own.
     *
     * @param array<string, mixed> $input enabled, source, monthly_credit_cap, monthly_request_cap, key
     */
    public function operatorUpdate(Actor $actor, ?int $version, #[\SensitiveParameter] array $input): DomainIconSettings
    {
        Access::requireOperator($actor);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag; "v0" when nothing was set yet) so a concurrent change is not overwritten.');
        }
        $before = $this->operatorSettings();
        $given = self::parse($input, $before, false);
        $account = null;
        if (array_key_exists('key', $given)) {
            $account = ($given['source'] ?? $before->source) === DomainIconSettings::SOURCE_CDN_TEST
                ? $this->checkPublishable('logo-dev-key-check:operator', $given['key'])
                : $this->check('logo-dev-key-check:operator', $given['key']);
        }
        return $this->db->transaction(function () use ($actor, $version, $given, $account): DomainIconSettings {
            $this->db->execute('INSERT IGNORE INTO platform_domain_icons (id) VALUES (1)');
            $this->db->row('SELECT id FROM platform_domain_icons WHERE id = 1 FOR UPDATE');
            $current = $this->operatorSettings();
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The operator key's setting changed since version $version; it is at version {$current->version}. Load it again.");
            }
            [$set, $events] = $this->changes($current, $given, $account, 'platform_domain_icons', fn (#[\SensitiveParameter] string $key): string => $this->secrets->seal(self::AREA, self::OPERATOR, self::OPERATOR_PURPOSE, $key), $actor->labelIn(null));
            if ($set === []) {
                return $current;
            }
            $this->writeOperator($actor, $version, $set);
            foreach ($events as [$action, $detail]) {
                $this->audit->record($actor, null, $action, 'platform', 'domain_icons', $detail);
            }
            return $this->operatorSettings();
        });
    }

    /**
     * Removes the operator key (platform_domain_icons.key_delete, #1498): the sealed value goes, with what logo.dev
     * said of its account. The tenants on it look nothing up until a key is set again, by an operator or by the
     * tenant itself; the icons in the shared store stay.
     */
    public function operatorDeleteKey(Actor $actor): DomainIconSettings
    {
        Access::requireOperator($actor);
        return $this->db->transaction(function () use ($actor): DomainIconSettings {
            $this->db->execute('INSERT IGNORE INTO platform_domain_icons (id) VALUES (1)');
            $this->db->row('SELECT id FROM platform_domain_icons WHERE id = 1 FOR UPDATE');
            $current = $this->operatorSettings();
            if (!$current->keySet) {
                return $current;
            }
            $this->writeOperator($actor, $current->version, [
                'key_sealed' => null, 'key_set_at' => null, 'key_set_by_label' => null, 'key_refused_at' => null,
                'account_plan' => null, 'account_credits_remaining' => null, 'account_monthly_allowance' => null, 'account_renews_at' => null, 'account_checked_at' => null,
                'paused_until' => null, 'paused_reason' => null,
            ]);
            $this->audit->record($actor, null, 'platform_domain_icons.key_removed', 'platform', 'domain_icons', ['was_enabled' => $current->enabled]);
            return $this->operatorSettings();
        });
    }

    /** @param array<string, mixed> $set */
    private function writeOperator(Actor $actor, int $version, array $set): void
    {
        $this->db->update('platform_domain_icons', $set + ['version' => $version + 1, 'updated_at' => $this->db->now(), 'updated_by_label' => $actor->labelIn(null)], ['id' => 1]);
    }

    /**
     * The operator key, opened, for mk-mail's run of the tenants on it (POST /internal/v1/domain-icons/operator-key,
     * #1498): the one place it is opened. Only while the operator setting is active (on, a key logo.dev has not
     * refused); null otherwise, and for a sealed value that does not open. Logged and counted as a tenant's key.
     */
    public function operatorKeyForMailServer(): ?string
    {
        $row = $this->db->row('SELECT enabled, key_sealed, key_refused_at FROM platform_domain_icons WHERE id = 1');
        if ($row === null || !(bool) $row['enabled'] || $row['key_sealed'] === null || $row['key_refused_at'] !== null) {
            return null;
        }
        try {
            $key = $this->secrets->open(self::AREA, self::OPERATOR, self::OPERATOR_PURPOSE, (string) $row['key_sealed']);
        } catch (CryptoException) {
            $this->log->warning('domain icon operator key does not open', []);
            return null;
        }
        $this->handedOver(self::OPERATOR);
        return $key;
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
     * The never look up list (never_look_up, #1492) is given whole and replaces the one kept; an empty list is none.
     *
     * @param array<string, mixed> $input enabled, source, monthly_credit_cap, monthly_request_cap, never_look_up, key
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
                ? $this->checkPublishable("logo-dev-key-check:{$tenant->id}", $given['key'])
                : $this->check("logo-dev-key-check:{$tenant->id}", $given['key']);
        }
        return $this->db->transaction(function () use ($actor, $tenant, $version, $given, $account): DomainIconSettings {
            // The tenant's row, not the setting's: there may be none yet, and two first saves must not both insert.
            $this->db->row('SELECT id FROM tenants WHERE id = ? FOR UPDATE', [$tenant->id]);
            $current = $this->forTenant($tenant->id);
            if ($current->version !== $version) {
                throw Failure::preconditionFailed("The domain icon setting changed since version $version; it is at version {$current->version}. Load it again.");
            }
            [$set, $events] = $this->changes($current, $given, $account, 'domain_icons', fn (#[\SensitiveParameter] string $key): string => $this->secrets->seal(self::AREA, $tenant->publicId, self::PURPOSE, $key), $actor->labelIn($tenant->id));
            if ($set === []) {
                return $this->shown($tenant->id);
            }
            $this->write($tenant->id, $actor, $version, $set);
            foreach ($events as [$action, $detail]) {
                $this->audit->record($actor, $tenant->id, $action, 'tenant', $tenant->publicId, $detail);
            }
            return $this->shown($tenant->id);
        });
    }

    /**
     * What an update changes, and its audit events, each without the key; the key given is sealed with $seal.
     *
     * @param array<string, mixed> $given what parse() took
     * @param array{plan: ?string, credits_remaining: ?int, monthly_allowance: ?int, renews_at: ?string}|null $account what logo.dev said of a key given
     * @param \Closure(string): string $seal
     * @return array{0: array<string, mixed>, 1: list<array{0: string, 1: array<string, mixed>}>}
     */
    private function changes(DomainIconSettings $current, #[\SensitiveParameter] array $given, ?array $account, string $family, \Closure $seal, string $label): array
    {
        $set = [];
        $events = [];
        if (array_key_exists('enabled', $given) && $given['enabled'] !== $current->enabled) {
            $set['enabled'] = $given['enabled'] ? 1 : 0;
            $events[] = [$given['enabled'] ? "$family.enabled" : "$family.disabled", ['key_set' => $current->keySet || $account !== null]];
        }
        if (array_key_exists('source', $given) && $given['source'] !== $current->source) {
            $set['source'] = $given['source'];
            $events[] = ["$family.source_changed", ['before' => $current->source, 'after' => $given['source']]];
        }
        if (array_key_exists('monthly_credit_cap', $given) && $given['monthly_credit_cap'] !== $current->monthlyCreditCap) {
            $set['monthly_credit_cap'] = $given['monthly_credit_cap'];
            $events[] = ["$family.cap_changed", ['before' => $current->monthlyCreditCap, 'after' => $given['monthly_credit_cap']]];
        }
        if (array_key_exists('monthly_request_cap', $given) && $given['monthly_request_cap'] !== $current->monthlyRequestCap) {
            $set['monthly_request_cap'] = $given['monthly_request_cap'];
            $events[] = ["$family.request_cap_changed", ['before' => $current->monthlyRequestCap, 'after' => $given['monthly_request_cap']]];
        }
        if (array_key_exists('never_look_up', $given) && $given['never_look_up'] !== $current->neverLookUp) {
            $set['never_look_up'] = $given['never_look_up'] === [] ? null : implode("\n", $given['never_look_up']);
            $events[] = ["$family.never_look_up_changed", ['before' => count($current->neverLookUp), 'after' => count($given['never_look_up'])]];
        }
        if ($account !== null) {
            $now = $this->db->now();
            $set += [
                'key_sealed' => $seal($given['key']),
                'key_set_at' => $now,
                'key_set_by_label' => $label,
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
            $events[] = [$current->keySet ? "$family.key_replaced" : "$family.key_set", ['plan' => $account['plan']]];
        }
        return [$set, $events];
    }

    /**
     * Removes the kept key: the sealed value is deleted, and with it what logo.dev said of its account. The switch and
     * the cap stay; while on, the tenant then runs on the operator key if that is active. No key kept is not an error and changes nothing.
     */
    public function deleteKey(Actor $actor, string $tenantPublicId): DomainIconSettings
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::DOMAIN_ICONS_WRITE);
        return $this->db->transaction(function () use ($actor, $tenant): DomainIconSettings {
            $this->db->row('SELECT id FROM tenants WHERE id = ? FOR UPDATE', [$tenant->id]);
            $current = $this->forTenant($tenant->id);
            if (!$current->keySet) {
                return $this->shown($tenant->id);
            }
            $this->write($tenant->id, $actor, $current->version, [
                'key_sealed' => null, 'key_set_at' => null, 'key_set_by_label' => null, 'key_refused_at' => null,
                'account_plan' => null, 'account_credits_remaining' => null, 'account_monthly_allowance' => null, 'account_renews_at' => null, 'account_checked_at' => null,
                'paused_until' => null, 'paused_reason' => null,
            ]);
            $this->audit->record($actor, $tenant->id, 'domain_icons.key_removed', 'tenant', $tenant->publicId, ['was_enabled' => $current->enabled]);
            return $this->shown($tenant->id);
        });
    }

    /**
     * Remove icons (#1495, decision 5 of the plan and the owner's answer A to question 2310): deletes the icons stored
     * for the tenant, and turns the setting off in the same step, so no run fetches them again. Owners only
     * (domain_icons:write), with an explicit confirm (true), as it cannot be undone.
     *
     * - The setting goes off first (audited as domain_icons.disabled, as a save would), so a run that starts after it
     *   does not list the tenant.
     * - Then mk-mail removes them (POST /internal/v1/domain-icons/remove on its internal port): the tenant's own
     *   references and lookup state, every icon in its own store, and of the shared store of the operator key only
     *   the icons no other tenant references. It answers a count, never a domain.
     * - Then the status shows none, and domain_icons.removed is audited with that count and no domain.
     *
     * Turning the setting on again fetches every icon anew, and spends credits or CDN requests again. Without mk-mail
     * (no MAILSERVER_URL) or when it does not answer: 503, and no icon is removed; the setting stays off.
     */
    public function removeIcons(Actor $actor, string $tenantPublicId, mixed $confirm): DomainIconSettings
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::DOMAIN_ICONS_WRITE);
        if ($confirm !== true) {
            throw Failure::field('/confirm', 'confirm_required', 'Removing the icons cannot be undone. Send "confirm": true to remove them.');
        }
        $this->db->transaction(function () use ($actor, $tenant): void {
            $this->db->row('SELECT id FROM tenants WHERE id = ? FOR UPDATE', [$tenant->id]);
            $current = $this->forTenant($tenant->id);
            if ($current->enabled) {
                $this->write($tenant->id, $actor, $current->version, ['enabled' => 0]);
                $this->audit->record($actor, $tenant->id, 'domain_icons.disabled', 'tenant', $tenant->publicId, ['key_set' => $current->keySet, 'for' => 'remove_icons']);
            }
        });
        $removed = $this->removeOnMailServer($tenant->id);
        return $this->db->transaction(function () use ($actor, $tenant, $removed): DomainIconSettings {
            $this->db->row('SELECT id FROM tenants WHERE id = ? FOR UPDATE', [$tenant->id]);
            $this->db->update('tenant_domain_icons', ['icons_found' => 0, 'domains_without_logo' => 0], ['tenant_id' => $tenant->id]);
            $this->audit->record($actor, $tenant->id, 'domain_icons.removed', 'tenant', $tenant->publicId, ['icons' => $removed]);
            return $this->shown($tenant->id);
        });
    }

    /**
     * A tenant's icons removed before the tenant is erased (#1495): by the same call as Remove icons. Only for a
     * tenant that may have icons (mayHaveIcons), and only where mk-mail is set (MAILSERVER_URL): a 503 when it does not
     * answer, so the erasure stops and nothing of the tenant is erased.
     */
    public function removeBeforeErasure(int $tenantId): void
    {
        if ($this->mail === null || !$this->mayHaveIcons($tenantId)) {
            return;
        }
        $this->removeOnMailServer($tenantId);
    }

    /**
     * Whether icons may ever have been looked up for a tenant: it has a row, or the operator's setting was ever saved,
     * as the operator key serves the tenants that never chose too (#2227).
     */
    private function mayHaveIcons(int $tenantId): bool
    {
        return $this->db->value('SELECT 1 FROM tenant_domain_icons WHERE tenant_id = ?', [$tenantId]) !== null
            || $this->operatorSettings()->version > 0;
    }

    /** mk-mail's removal of a tenant's icons; the count it removed. A tenant without a mail store has none. */
    private function removeOnMailServer(int $tenantId): int
    {
        $store = $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenantId]);
        if ($store === null || $store === false || $store === '') {
            return 0;
        }
        $refused = Failure::unavailable('mail_server_unavailable', 'The mail server could not remove the icons now, so none was removed. Try again in a minute.');
        if ($this->mail === null) {
            throw $refused;
        }
        try {
            ['status' => $status, 'body' => $body] = $this->mail->post(self::REMOVE_CALL, ['tenant_store_id' => (string) $store]);
        } catch (MailServerUnavailable) {
            throw $refused;
        }
        $count = $body['icons_removed'] ?? null;
        if ($status !== 200 || !is_int($count) || $count < 0) {
            $this->log->warning('domain icons not removed by the mail server', ['tenant_id' => $tenantId, 'status' => $status]);
            throw $refused;
        }
        return $count;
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
            $key = $this->secrets->open(self::AREA, $tenantPublicId, self::PURPOSE, (string) $row['key_sealed']);
        } catch (CryptoException) {
            $this->log->warning('domain icon key does not open', ['tenant' => $tenantPublicId]);
            return null;
        }
        $this->handedOver($tenantPublicId);
        return $key;
    }

    /** The context a tenant's key is sealed with (TenantSecret's): a copy on another tenant's row does not open. */
    public static function context(string $tenantPublicId): string
    {
        return TenantSecret::context(self::AREA, $tenantPublicId, self::PURPOSE);
    }

    /**
     * What logo.dev says of the key's account; a 422 under /key when it refuses the key, 503 when it cannot be asked.
     *
     * @return array{plan: ?string, credits_remaining: ?int, monthly_allowance: ?int, renews_at: ?string}
     */
    private function check(string $limit, #[\SensitiveParameter] string $key): array
    {
        try {
            [$ok, , $reset] = $this->limiter->hit($limit, self::KEY_CHECKS_PER_HOUR, 3600);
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
    private function checkPublishable(string $limit, #[\SensitiveParameter] string $key): array
    {
        try {
            [$ok, , $reset] = $this->limiter->hit($limit, self::KEY_CHECKS_PER_HOUR, 3600);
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
     * requests for the CDN test mode), a pause still running, and the tenant's own mail domains and its own never look
     * up list (#1492), which are never looked up.
     *
     * #1498, #2227: account says whose key it runs on (DomainIconSource). A tenant without a key of its own that did not
     * switch icons off, one that never chose too, is listed on the operator key (account operator) while that is on and not refused, with the operator key's source, cap, spend and
     * pause; mk-mail runs those tenants as one job on one shared store.
     *
     * @return list<array<string, mixed>>
     */
    public function tenantsForMailServer(): array
    {
        $operator = $this->db->row('SELECT * FROM platform_domain_icons WHERE id = 1');
        $operatorActive = DomainIconSettings::operatorFromRow($operator)->active();
        $rows = $this->db->rows(
            'SELECT t.id, t.public_id, t.mail_store_id, i.key_sealed IS NULL AS on_operator, i.source, i.monthly_credit_cap, i.monthly_request_cap, i.credits_month, i.credits_spent, i.requests_month, i.requests_spent, i.paused_until, i.paused_reason, i.never_look_up'
            . ' FROM tenants t LEFT JOIN tenant_domain_icons i ON i.tenant_id = t.id LEFT JOIN tenants p ON p.id = t.parent_tenant_id'
            . ' WHERE (' . DomainIconSource::OWN_SQL . ($operatorActive ? ' OR ' . DomainIconSource::OPERATOR_SQL : '') . ')'
            . " AND t.mail_store_id IS NOT NULL AND t.deleted_at IS NULL AND t.status = 'active'"
            . " AND (p.id IS NULL OR (p.deleted_at IS NULL AND p.status = 'active'))"
            . ' ORDER BY t.id LIMIT ' . self::MAX_LISTED,
        );
        $now = $this->clock->now()->setTimezone(new \DateTimeZone('UTC'));
        $month = $now->format('Y-m');
        $out = [];
        foreach ($rows as $r) {
            $onOperator = (bool) $r['on_operator'];
            if ($onOperator && is_array($operator)) {
                // the account's figures, the same for every tenant on it
                $r = ['id' => $r['id'], 'public_id' => $r['public_id'], 'mail_store_id' => $r['mail_store_id'], 'never_look_up' => $r['never_look_up']] + $operator;
            }
            $cdn = $r['source'] === DomainIconSettings::SOURCE_CDN_TEST;
            $paused = $r['paused_until'] !== null && new \DateTimeImmutable((string) $r['paused_until'], new \DateTimeZone('UTC')) > $now;
            $cap = $cdn ? $r['monthly_request_cap'] : $r['monthly_credit_cap'];
            $spent = $cdn
                ? ($r['requests_month'] === $month ? (int) $r['requests_spent'] : 0)
                : ($r['credits_month'] === $month ? (int) $r['credits_spent'] : 0);
            $out[] = [
                'tenant' => (string) $r['public_id'],
                'tenant_store_id' => (string) $r['mail_store_id'],
                'account' => $onOperator ? DomainIconSource::BY_OPERATOR : DomainIconSource::BY_TENANT,
                'source' => $cdn ? DomainIconSettings::SOURCE_CDN_TEST : DomainIconSettings::SOURCE_API,
                'monthly_cap' => $cap === null ? null : (int) $cap,
                'spent_this_month' => $spent,
                'paused_until' => $paused ? Time::api((string) $r['paused_until']) : null,
                'paused_reason' => $paused ? $r['paused_reason'] : null,
                'own_domains' => array_map('strval', $this->db->column(
                    'SELECT domain FROM mail_domains WHERE tenant_id = ? AND deleted_at IS NULL ORDER BY domain LIMIT ' . self::MAX_OWN_DOMAINS,
                    [(int) $r['id']],
                )),
                'never_look_up' => array_slice(DomainIconSettings::lines($r['never_look_up']), 0, self::MAX_NEVER_LOOK_UP),
            ];
        }
        return $out;
    }

    /**
     * What a run of mk-mail's lookups found (POST /internal/v1/domain-icons/{tenant}/status, #1480): the counts, what
     * it spent (credits or CDN requests, by the tenant's source), a pause and why, a key logo.dev refused, and for the
     * API what /v2/account answered. It does not move the setting's version: an owner's edit is never refused for a
     * run. A tenant that never chose and ran on the operator key gets a row at version 0 for its counts, which is not a
     * choice (#2227). False for a tenant no run can have been for.
     *
     * @param array{icons_found: int, domains_without_logo: int, spent: int, key_refused: bool, paused_until: ?string, paused_reason: ?string, account: ?array{credits_remaining: ?int, monthly_allowance: ?int, renews_at: ?string}} $report
     */
    public function reportFromMailServer(string $tenantPublicId, array $report): bool
    {
        $tenant = $this->tenants->find($tenantPublicId);
        if ($tenant === null || !$this->mayHaveIcons($tenant->id)) {
            return false;
        }
        $this->ensureRow($tenant->id);
        return $this->applyReport('tenant_domain_icons', ['tenant_id' => $tenant->id], $tenant->publicId, $report);
    }

    /**
     * What a run of the operator key found and spent (POST /internal/v1/domain-icons/operator-status, #1498), as
     * reportFromMailServer() for a tenant: the spend goes to the operator key's month, a refusal marks the operator key
     * refused (and no tenant is put on it until an operator replaces it). False while there is no operator setting.
     *
     * @param array{icons_found: int, domains_without_logo: int, spent: int, key_refused: bool, paused_until: ?string, paused_reason: ?string, account: ?array{credits_remaining: ?int, monthly_allowance: ?int, renews_at: ?string}} $report
     */
    public function reportOperatorFromMailServer(array $report): bool
    {
        return $this->applyReport('platform_domain_icons', ['id' => 1], self::OPERATOR, $report);
    }

    /**
     * @param array<string, int> $where
     * @param array{icons_found: int, domains_without_logo: int, spent: int, key_refused: bool, paused_until: ?string, paused_reason: ?string, account: ?array{credits_remaining: ?int, monthly_allowance: ?int, renews_at: ?string}} $report
     */
    private function applyReport(string $table, array $where, string $label, array $report): bool
    {
        $column = (string) array_key_first($where);
        return $this->db->transaction(function () use ($table, $where, $column, $label, $report): bool {
            $row = $this->db->row("SELECT source, credits_month, credits_spent, requests_month, requests_spent, key_refused_at FROM $table WHERE $column = ? FOR UPDATE", [$where[$column]]);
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
                $this->log->warning('domain icon key refused by logo.dev', ['tenant' => $label, 'source' => $row['source']]);
            }
            if (!$cdn && $report['account'] !== null) {
                $set += [
                    'account_credits_remaining' => $report['account']['credits_remaining'],
                    'account_monthly_allowance' => $report['account']['monthly_allowance'],
                    'account_renews_at' => $report['account']['renews_at'] === null ? null : Time::fromApi($report['account']['renews_at']),
                    'account_checked_at' => $now,
                ];
            }
            $this->db->update($table, $set, $where);
            return true;
        });
    }

    /** @param array<string, mixed> $set */
    private function write(int $tenantId, Actor $actor, int $version, array $set): void
    {
        $set += ['version' => $version + 1, 'updated_at' => $this->db->now(), 'updated_by_label' => $actor->labelIn($tenantId)];
        if ($version === 0) {
            $this->ensureRow($tenantId);
        }
        $this->db->update('tenant_domain_icons', $set, ['tenant_id' => $tenantId]);
    }

    /**
     * The row of a tenant that has none yet, at version 0, with what a tenant without a row has: switched on (#2227; the
     * column's own default is off) and the default cap. A row that is there stays as it is.
     */
    private function ensureRow(int $tenantId): void
    {
        $this->db->execute(
            "INSERT IGNORE INTO tenant_domain_icons (tenant_id, enabled, monthly_credit_cap, version, updated_at, updated_by_label) VALUES (?, 1, ?, 0, ?, '')",
            [$tenantId, DomainIconSettings::DEFAULT_CAP, $this->db->now()],
        );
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
    private static function parse(#[\SensitiveParameter] array $input, DomainIconSettings $current, bool $tenant = true): array
    {
        // the operator key has no never look up list of its own (#1498): each tenant on it keeps its own
        $known = $tenant ? ['enabled', 'source', 'monthly_credit_cap', 'monthly_request_cap', 'never_look_up', 'key'] : ['enabled', 'source', 'monthly_credit_cap', 'monthly_request_cap', 'key'];
        $fields = (new Fields($input))->only($known)->bool('enabled', 'enabled');
        if ($tenant && array_key_exists('never_look_up', $input)) {
            [$list, $error] = self::neverLookUp($input['never_look_up']);
            if ($list !== null) {
                $fields->accept('never_look_up', $list);
            } else {
                $fields->error('never_look_up', $error[0], $error[1]);
            }
        }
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
        /** @var array{enabled?: bool, source?: string, monthly_credit_cap?: ?int, monthly_request_cap?: ?int, never_look_up?: list<string>, key?: string} */
        return $fields->done();
    }

    /**
     * The never look up list given (#1492): a list of at most MAX_NEVER_LOOK_UP plain host names, each one read as
     * mk-mail reads a domain (lower case, without a final dot), the same name twice kept once, in the order given.
     * Refused, naming the first few entries that are not a plain host name: anything with a scheme, a path, a port, an
     * @, a wildcard or a space, a single label, an IP address, a label over 63 or a name over 253 bytes, and a name
     * that is not ASCII (its xn-- form is taken).
     *
     * @return array{0: ?list<string>, 1: array{0: string, 1: string}}
     */
    public static function neverLookUp(mixed $given): array
    {
        if (!is_array($given) || !array_is_list($given)) {
            return [null, ['type', 'The never look up list is a list of domain names.']];
        }
        $out = [];
        $bad = [];
        foreach ($given as $i => $entry) {
            $host = is_string($entry) ? self::hostName($entry) : null;
            if ($host === null) {
                $bad[] = is_string($entry) && trim($entry) !== ''
                    ? '"' . (mb_strlen(trim($entry)) > 60 ? mb_substr(trim($entry), 0, 60) . '…' : trim($entry)) . '"'
                    : 'entry ' . ($i + 1);
                continue;
            }
            $out[$host] = true;
        }
        if ($bad !== []) {
            $named = implode(', ', array_slice($bad, 0, 5)) . (count($bad) > 5 ? ' and ' . (count($bad) - 5) . ' more' : '');
            return [null, ['host_name', "Each line is one domain name, such as example.com, with no https://, path, @ or *. Not a domain name: $named. A name in another script goes in its xn-- form."]];
        }
        if (count($out) > self::MAX_NEVER_LOOK_UP) {
            return [null, ['too_many', 'The never look up list holds at most ' . self::MAX_NEVER_LOOK_UP . ' domains; this one has ' . count($out) . '.']];
        }
        return [array_keys($out), ['', '']];
    }

    /** A plain host name, lower case and without a final dot, as mk-mail's domainicons.Plain reads one; null otherwise. */
    public static function hostName(string $entry): ?string
    {
        $host = strtolower(trim($entry));
        if (str_ends_with($host, '.')) {
            $host = substr($host, 0, -1);
        }
        if ($host === '' || strlen($host) > 253) {
            return null;
        }
        $labels = explode('.', $host);
        if (count($labels) < 2 || ctype_digit(end($labels))) {
            return null;
        }
        foreach ($labels as $label) {
            if (preg_match('/\A[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\z/', $label) !== 1) {
                return null;
            }
        }
        return $host;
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
