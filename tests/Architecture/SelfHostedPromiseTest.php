<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use PHPUnit\Framework\TestCase;

/**
 * Mailkern is open source and self-hosted only (the owner, 2027-01-02): the texts a visitor reads first promise no
 * hosted service, trial or monthly price of ours, and say where a company asks for an enterprise licence.
 */
final class SelfHostedPromiseTest extends TestCase
{
    public function testTheReadmeAndTheLicencePagePromiseNoServiceOfOurs(): void
    {
        foreach (['README.md', 'LICENSING.md'] as $file) {
            $text = (string) file_get_contents(dirname(__DIR__, 2) . '/' . $file);
            self::assertDoesNotMatchRegularExpression('/hosted (service|version|edition|plan)|free trial|per month/i', $text, $file);
            self::assertStringContainsString('on your own server', $text, $file);
            self::assertStringContainsString('nterprise licence', $text, $file);
            self::assertStringContainsString('https://mailkern.com/contact', $text, $file);
        }
    }
}
