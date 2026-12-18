<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

/**
 * What the test of a Microsoft 365 app found (#1095): whether Microsoft starts a sign-in with it, and if not the likely
 * cause in plain words, with Microsoft's own error code (AADSTS...) and text when it gave them.
 */
final readonly class Microsoft365AppTestResult
{
    public const string OK = 'ok';
    /** The app takes one organisation only, and none was given (or a name that stands for any). */
    public const string TENANT_NEEDED = 'tenant_needed';
    public const string APP_NOT_FOUND = 'app_not_found';
    public const string TENANT_NOT_FOUND = 'tenant_not_found';
    public const string PUBLIC_CLIENT_OFF = 'public_client_off';
    /** Microsoft refused the app for another reason: its own words say which. */
    public const string REFUSED = 'refused';

    public function __construct(
        public string $result,
        public string $message,
        public ?string $microsoftCode = null,
        public ?string $microsoftMessage = null,
    ) {
    }

    /** @return array<string, mixed> */
    public function toApi(): array
    {
        return [
            'object' => 'microsoft_365_app_test',
            'ok' => $this->result === self::OK,
            'result' => $this->result,
            'message' => $this->message,
            'microsoft_code' => $this->microsoftCode,
            'microsoft_message' => $this->microsoftMessage,
        ];
    }
}
