<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

use PHPUnit\Framework\TestCase;

/**
 * The end-to-end specification of Mailkern's own mail server (docs/MAILSERVER.md, section 8).
 *
 * Every test in this folder is the specification of one behaviour, with its steps in its doc comment. Until its
 * milestone is built it is skipped with a message naming that milestone; the milestone turns it green. The suite
 * runs on its own: `php bin/test --testsuite mailserver-e2e`. Architecture\MailserverSpecTest keeps this folder
 * and the table in docs/MAILSERVER.md in step.
 */
abstract class MailserverSpecCase extends TestCase
{
    protected function notBuilt(string $milestone): never
    {
        self::markTestSkipped("Not built yet: milestone $milestone of docs/MAILSERVER.md, section 8.");
    }
}
