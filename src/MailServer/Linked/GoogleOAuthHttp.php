<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Linked;

/**
 * The calls the control plane makes to Google's OAuth 2.0 token endpoint (work item #1036): exchanging the code of a
 * sign-in, and getting a new access token with the refresh token. Each is a form POST to a fixed Google address
 * (GoogleOAuth::TOKEN_URL) over HTTPS, and the answer is read as JSON.
 *
 * The form holds the client secret and a code or a refresh token, and the answer holds tokens. An implementation logs
 * none of it, and an exception it throws does not quote it.
 *
 * The real one is CurlGoogleOAuthHttp. The test environment gets NoLiveGoogleOAuthHttp, which refuses every call.
 * Tests use the fake OAuth server (tests/Fakes/FakeGoogleOAuthServer.php).
 */
interface GoogleOAuthHttp
{
    /**
     * @param array<string, string> $form
     * @return array{status: int, body: array<string, mixed>} the status, and the JSON object answered ([] when none)
     * @throws \RuntimeException when no answer came (connection, TLS, timeout)
     */
    public function post(string $url, #[\SensitiveParameter] array $form): array;
}
