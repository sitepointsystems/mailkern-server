<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\MailServer\Import\Microsoft365App;
use Mailkern\MailServer\Import\MicrosoftDeviceCode;

/**
 * Microsoft's device code endpoint with no network (#1095): it knows the apps a test registers and answers as Microsoft
 * does, refusals with the error numbers and the shape of text Microsoft gives.
 */
final class FakeMicrosoftDeviceCode implements MicrosoftDeviceCode
{
    public const string DEVICE_CODE = 'device-code-never-shown';

    /** @var array<string, string> client id => the one tenant it is registered in */
    public array $apps = [];

    /** @var list<Microsoft365App> what was asked, in order */
    public array $asked = [];

    /** @var array{status: int, body: array<string, mixed>}|null answered instead, whatever is asked */
    public ?array $answer = null;

    public bool $down = false;

    public function ask(Microsoft365App $app): array
    {
        $this->asked[] = $app;
        if ($this->down) {
            throw new \RuntimeException('Microsoft did not answer.');
        }
        if ($this->answer !== null) {
            return $this->answer;
        }
        if ($app->tenant === null) {
            return self::refusal(50059, 'No tenant-identifying information found in either the request or implied by any provided credentials.');
        }
        if (!in_array($app->tenant, $this->apps, true)) {
            return self::refusal(90002, "Tenant '{$app->tenant}' not found. Check to make sure you have the correct tenant ID.");
        }
        if (($this->apps[$app->clientId] ?? null) !== $app->tenant) {
            return self::refusal(700016, "Application with identifier '{$app->clientId}' was not found in the directory 'Example'.", 'unauthorized_client');
        }
        return ['status' => 200, 'body' => ['user_code' => 'ABCD-EFGH', 'device_code' => self::DEVICE_CODE, 'verification_uri' => 'https://microsoft.com/devicelogin', 'expires_in' => 900, 'interval' => 5]];
    }

    /** @return array{status: int, body: array<string, mixed>} */
    public static function refusal(int $number, string $words, string $error = 'invalid_request'): array
    {
        return ['status' => 400, 'body' => [
            'error' => $error,
            'error_description' => "AADSTS$number: $words Trace ID: 0a1b2c3d-0000-0000-0000-000000000000 Correlation ID: 1a1b2c3d-0000-0000-0000-000000000000 Timestamp: 2026-12-13 08:00:00Z",
            'error_codes' => [$number],
        ]];
    }
}
