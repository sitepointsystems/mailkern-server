<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

/** SPF, DKIM and DMARC on received mail (docs/MAILSERVER.md, sections 4 and 8, tests 6 to 8). */
final class AuthenticationResultsTest extends MailserverSpecCase
{
    /**
     * 6. The test DNS zone publishes SPF, a DKIM key and DMARC p=reject for sender.example. Send a message signed
     * with the test key from an address SPF allows. The stored message's Authentication-Results says spf=pass,
     * dkim=pass and dmarc=pass, and Received-SPF says pass.
     */
    public function testASignedMessageFromAnAlignedDomainPassesSpfDkimAndDmarc(): void
    {
        $this->notBuilt('M1');
    }

    /**
     * 7. Same zone, an unsigned message from an address SPF does not allow. Expect the reject policy applied
     * (550 5.7.1), and a dmarc trace event that shows the policy and both alignments as fail. With the tenant's
     * policy set to quarantine DMARC failures instead, the message is in the quarantine.
     */
    public function testAnUnsignedMessageFromAStrictDomainFailsDmarc(): void
    {
        $this->notBuilt('M1');
    }

    /**
     * 8. Send a message that already carries an Authentication-Results header with our authserv-id claiming
     * pass. The stored copy carries only the header we wrote.
     */
    public function testAForgedAuthenticationResultsHeaderIsRemoved(): void
    {
        $this->notBuilt('M1');
    }
}
