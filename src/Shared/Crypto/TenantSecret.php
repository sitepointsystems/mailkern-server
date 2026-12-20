<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Shared\Crypto;

/**
 * A secret a tenant keeps with Mailkern for one area and purpose (work item #1465, choice 2 of the S1 addendum of plan
 * #1433): the logo.dev key of the domain icons (area domain_icons, purpose logo_dev_key) and the OpenRouter key of AI
 * assist (area tenant_ai, purpose openrouter_key).
 *
 * The value is sealed with Encryptor under the context "<area>:<tenant public id>:<purpose>", so a sealed value copied
 * onto another tenant's row, or into another area or purpose, does not open. That is byte for byte the context the
 * domain icons sealed their keys with before this helper (DomainIconService::context()), so every key sealed so far
 * still opens.
 *
 * A value is opened only where it is used. Who calls open() is checked by tests (TenantSecretTest).
 */
final class TenantSecret
{
    private const string NAME = '/\A[a-z][a-z0-9_]{0,40}\z/';

    public function __construct(private readonly Encryptor $encryptor)
    {
    }

    /** The context a secret of the tenant is sealed with, for an area and a purpose. */
    public static function context(string $area, string $tenantPublicId, string $purpose): string
    {
        if (preg_match(self::NAME, $area) !== 1 || preg_match(self::NAME, $purpose) !== 1 || $tenantPublicId === '' || str_contains($tenantPublicId, ':')) {
            throw new \InvalidArgumentException('A tenant secret needs an area, a tenant and a purpose without a colon.');
        }
        return "$area:$tenantPublicId:$purpose";
    }

    public function seal(string $area, string $tenantPublicId, string $purpose, #[\SensitiveParameter] string $value): string
    {
        return $this->encryptor->encrypt($value, self::context($area, $tenantPublicId, $purpose));
    }

    /** @throws CryptoException when the value does not open: another tenant's, area's or purpose's, or damaged */
    public function open(string $area, string $tenantPublicId, string $purpose, string $sealed): string
    {
        return $this->encryptor->decrypt($sealed, self::context($area, $tenantPublicId, $purpose));
    }
}
