<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

/** Erasing a tenant removes its mail (docs/MAILSERVER.md, sections 2 and 8, test 18). */
final class ErasureTest extends MailserverSpecCase
{
    /**
     * 18. Erase a tenant through the API. Within the change feed's interval its logins fail, its store directory
     * is gone, mk-mail confirms the erasure back to the control plane, and the other tenant's mail is untouched.
     */
    public function testErasingATenantRemovesItsMailFromDisk(): void
    {
        $this->notBuilt('M1');
    }
}
