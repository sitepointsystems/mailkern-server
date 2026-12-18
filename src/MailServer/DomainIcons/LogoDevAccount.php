<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\DomainIcons;

/**
 * logo.dev's account call (work item #1425): GET https://api.logo.dev/v2/account with a secret key as
 * "Authorization: Bearer". It is not billed, and answers the plan and the API credits (data.plan, data.credits.remaining,
 * .monthly_allowance, .renews_at). The control plane asks it once when a key is saved, to tell a working key from a
 * wrong one before it is kept (docs: www.logo.dev/docs/api-reference/account/get-your-account).
 *
 * The key is in the request only: an implementation logs nothing of it, and an exception it throws does not quote it.
 * The real one is CurlLogoDevAccount; the test environment gets NoLiveLogoDevAccount, which refuses every call, and
 * tests use FakeLogoDev.
 */
interface LogoDevAccount
{
    public const string URL = 'https://api.logo.dev/v2/account';
    public const string HOST = 'api.logo.dev';

    /**
     * @return array{status: int, body: array<string, mixed>} the status, and the JSON object answered ([] when none)
     * @throws \RuntimeException when no answer came (connection, TLS, timeout)
     */
    public function get(#[\SensitiveParameter] string $key): array;

    /** The CDN's host, for the check of a publishable key in the CDN test mode (#1480). */
    public const string CDN_HOST = 'img.logo.dev';
    /** The domain the check asks for: logo.dev's own, which the CDN always has. */
    public const string CDN_CHECK_DOMAIN = 'logo.dev';

    /**
     * Checks a publishable key (pk_) for the CDN test mode (#1480) with one fetch of a known domain's logo from
     * https://img.logo.dev/logo.dev with format=jpg, fallback=404 and the key as token. There is no account call for a
     * publishable key. Nothing of the answer is kept but its status and content type.
     *
     * @return array{status: int, type: string} the status, and the content type answered ('' when none)
     * @throws \RuntimeException when no answer came (connection, TLS, timeout)
     */
    public function checkPublishable(#[\SensitiveParameter] string $key): array;
}
