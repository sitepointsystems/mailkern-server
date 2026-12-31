<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Architecture;

use Mailkern\MailServer\Mailbox;
use PHPUnit\Framework\TestCase;

/**
 * ActiveSync (#2873) is off for every mailbox by default, and its patent warning stands wherever it is offered: the
 * readme, the licence files, the third-party list, the extension's own docs, and the statement in its manifest, which
 * the admin shows next to the switch.
 */
final class ActiveSyncNoticeTest extends TestCase
{
    private const string EXTENSION = 'mailserver/extensions/activesync/';

    public function testANewMailboxDoesNotHaveIt(): void
    {
        self::assertNotContains('activesync', Mailbox::DEFAULT_PROTOCOLS);
    }

    public function testThePatentWarningStandsWhereItIsOffered(): void
    {
        $files = [
            'README.md',
            'LICENSING.md',
            'THIRD-PARTY-LICENSES.md',
            self::EXTENSION . 'README.md',
            self::EXTENSION . 'LICENSING.md',
            self::EXTENSION . 'docs/OPERATIONS.md',
            self::EXTENSION . 'docs/ACTIVESYNC.md',
            self::EXTENSION . 'extension.go',
        ];
        foreach ($files as $file) {
            $text = (string) file_get_contents(dirname(__DIR__, 2) . '/' . $file);
            self::assertStringContainsString('Microsoft holds patents on the ActiveSync protocol', $text, $file);
            self::assertStringContainsString('you should obtain a licence from Microsoft before you use it', $text, $file);
            self::assertMatchesRegularExpression('/Mailkern (itself )?holds no (such )?licence/', $text, $file);
            self::assertStringContainsString('AGPL', $text, $file);
        }
    }
}
