<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

/** The mail server while the PHP control plane is down (docs/MAILSERVER.md, sections 1 and 8, test 17). */
final class ControlPlaneOutageTest extends MailserverSpecCase
{
    /**
     * 17. Stop the control plane's internal API. A user who logged in within the hour still reads mail over
     * IMAP. Mail to a cached recipient is delivered, and its trace events reach the control plane once the API
     * is back. Mail to a recipient not in the cache gets 451, never 550. A login not in the cache gets a
     * temporary failure, never "wrong password".
     */
    public function testCachedMailboxesKeepWorkingAndUnknownRecipientsGetATemporaryFailure(): void
    {
        $this->notBuilt('M1');
    }
}
