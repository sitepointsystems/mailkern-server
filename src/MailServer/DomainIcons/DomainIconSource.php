<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\DomainIcons;

/**
 * Whose logo.dev key a tenant's domain icons run on (work item #2227), decided in this one place for mk-mail's tenant
 * list, the operator page's count, the tenant's page and the API, as AiSource does for AI assist:
 * 1. a tenant that switched domain icons off has none, on any key;
 * 2. a tenant with a key of its own runs on that key. It is never moved onto the operator's: not over its cap, not with
 *    a key logo.dev refused;
 * 3. a tenant without one runs on the platform operator's key while that is active. One that never chose (no row, or
 *    only the row a run's status made) counts as switched on (DomainIconSettings::$enabled);
 * 4. otherwise nothing is looked up.
 *
 * The SQL says rules 1 to 3 again for the lists over every tenant, with tenant_domain_icons LEFT JOINed as i.
 */
final class DomainIconSource
{
    /** Whose key a tenant runs on (#1498): its own, or the operator's. */
    public const string BY_TENANT = 'tenant';
    public const string BY_OPERATOR = 'operator';

    /** The tenants on a key of their own that runs. */
    public const string OWN_SQL = '(i.enabled = 1 AND i.key_sealed IS NOT NULL AND i.key_refused_at IS NULL)';
    /** The tenants the operator key serves while it is active: no key of their own, and not switched off. */
    public const string OPERATOR_SQL = '(COALESCE(i.enabled, 1) = 1 AND i.key_sealed IS NULL)';

    /** BY_TENANT, BY_OPERATOR, or null when nothing is looked up. */
    public static function of(DomainIconSettings $own, DomainIconSettings $operator): ?string
    {
        return match (true) {
            !$own->enabled => null,
            $own->keySet => $own->active() ? self::BY_TENANT : null,
            default => $operator->active() ? self::BY_OPERATOR : null,
        };
    }
}
