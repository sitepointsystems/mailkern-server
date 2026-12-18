<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

/** Receiving mail on port 25 (docs/MAILSERVER.md, section 8, tests 1 to 3). */
final class InboundDeliveryTest extends MailserverSpecCase
{
    /**
     * 1. Create a tenant, the domain mailkern-in.example with inbound on, and the mailbox
     * mailkern-alice@mailkern-in.example through the API. Send a plain message from a scripted SMTP sender to port 25.
     * Expect 250 with a trace id in the text. Log in over IMAP (993) and find the message in INBOX, with our
     * Received header first and the trace id in it.
     */
    public function testAMessageSentToPort25LandsInTheMailbox(): void
    {
        $this->notBuilt('M1');
    }

    /**
     * 2. RCPT TO an address the domain does not have. Expect 550 5.1.1. The trace shows the refused recipient,
     * and no file was written under the tenant's directory.
     */
    public function testAnUnknownRecipientIsRefusedAndNothingIsStored(): void
    {
        $this->notBuilt('M1');
    }

    /**
     * 3. Without authentication, try RCPT TO an outside domain plainly, with a percent-sign route
     * (mailkern-x%outside.example@mailkern-in.example), with a source route and with a quoted local part.
     * Expect every one refused, and nothing handed to the fake SES.
     */
    public function testThePort25ListenerIsNoOpenRelay(): void
    {
        $this->notBuilt('M1');
    }
}
