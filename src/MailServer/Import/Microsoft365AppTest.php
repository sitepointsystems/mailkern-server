<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

/**
 * The test of a Microsoft 365 app (#1095): asks Microsoft to start a sign-in with it, as an import does, and puts the
 * answer in plain words. The code a working app gets is thrown away: it is in no answer, log or audit entry.
 *
 * A working answer does not prove everything: that the app allows public client flows, and that Mail.Read,
 * Contacts.Read, Calendars.Read and ShortNotes.Read may be approved, show only when a person signs in. The message says so.
 */
final class Microsoft365AppTest
{
    /** Microsoft's error numbers (AADSTS...) with a cause to name; every other one is REFUSED, in Microsoft's words. */
    private const array CAUSES = [
        50059 => Microsoft365AppTestResult::TENANT_NEEDED,
        50194 => Microsoft365AppTestResult::TENANT_NEEDED,
        700016 => Microsoft365AppTestResult::APP_NOT_FOUND,
        90002 => Microsoft365AppTestResult::TENANT_NOT_FOUND,
        900023 => Microsoft365AppTestResult::TENANT_NOT_FOUND,
        70002 => Microsoft365AppTestResult::PUBLIC_CLIENT_OFF,
        7000218 => Microsoft365AppTestResult::PUBLIC_CLIENT_OFF,
    ];

    private const array MESSAGES = [
        Microsoft365AppTestResult::OK => 'Microsoft knows this app and starts a sign-in with it. Two things show only when a person signs in, so check them in Entra: the app allows public client flows, and it has the delegated permissions Mail.Read and, to bring the contacts, the calendars and the notes too, Contacts.Read, Calendars.Read and ShortNotes.Read.',
        Microsoft365AppTestResult::TENANT_NEEDED => 'This app is registered for one organisation only, so Microsoft needs to know which. Fill in the Directory (tenant) ID from the app\'s Overview page in Entra.',
        Microsoft365AppTestResult::APP_NOT_FOUND => 'Microsoft finds no app with this Application (client) ID in that organisation. Copy both IDs again from the app\'s Overview page in Entra: the Object ID next to them is another number, and the app must be registered in the organisation the Directory (tenant) ID names.',
        Microsoft365AppTestResult::TENANT_NOT_FOUND => 'Microsoft knows no organisation with this Directory (tenant) ID. Copy it again from the app\'s Overview page in Entra.',
        Microsoft365AppTestResult::PUBLIC_CLIENT_OFF => 'The app does not allow public client flows, which the sign-in with a code needs. Turn on "Allow public client flows" under Authentication in Entra.',
        Microsoft365AppTestResult::REFUSED => 'Microsoft does not start a sign-in with this app.',
    ];

    public function __construct(private readonly MicrosoftDeviceCode $microsoft)
    {
    }

    /** @throws \RuntimeException when Microsoft does not answer, or answers neither a code nor a refusal of the app */
    public function run(Microsoft365App $app): Microsoft365AppTestResult
    {
        ['status' => $status, 'body' => $body] = $this->microsoft->ask($app);
        if ($status === 200 && is_string($body['device_code'] ?? null) && is_string($body['user_code'] ?? null)) {
            return new Microsoft365AppTestResult(Microsoft365AppTestResult::OK, self::MESSAGES[Microsoft365AppTestResult::OK]);
        }
        // 429 and 5xx are Microsoft's trouble, not the app's.
        if ($status < 400 || $status === 429 || $status >= 500 || !is_string($body['error'] ?? null)) {
            throw new \RuntimeException("Microsoft answered the test with status $status.");
        }
        $words = is_string($body['error_description'] ?? null) ? $body['error_description'] : '';
        $number = preg_match('/AADSTS(\d{4,9})/', $words, $m) === 1 ? (int) $m[1] : 0;
        $result = self::CAUSES[$number] ?? Microsoft365AppTestResult::REFUSED;
        return new Microsoft365AppTestResult($result, self::MESSAGES[$result], $number === 0 ? null : "AADSTS$number", self::words($words));
    }

    /** Microsoft's own sentence: without its code, and without the trace and correlation ids and the time after it. */
    private static function words(string $description): ?string
    {
        $text = mb_scrub($description, 'UTF-8');
        $text = (string) preg_replace(['/\s*(?:Trace ID|Correlation ID|Timestamp):.*\z/s', '/\A\s*AADSTS\d+:\s*/', '/[\x00-\x20\x7F]+/'], ['', '', ' '], $text);
        $text = mb_substr(trim($text), 0, 400);
        return $text === '' ? null : $text;
    }
}
