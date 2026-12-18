<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

/** Authenticated submission and sending through the existing path (docs/MAILSERVER.md, sections 5 and 8, tests 10 to 12). */
final class SubmissionTest extends MailserverSpecCase
{
    /**
     * 10. Log in on 587 after STARTTLS, and on 465, with an app password. Submit a message to an outside address.
     * The fake SES receives one raw message with no DKIM-Signature by a mailkern-* key (#670: SES rewrites
     * Message-ID and Date and signs with Easy DKIM itself). The ledger has the message, and the trace shows
     * submitted, outbound_handed and outbound_result.
     */
    public function testAnAuthenticatedSubmissionIsRelayedWithoutAMailkernDkimSignature(): void
    {
        $this->notBuilt('M2');
    }

    /**
     * 11. On 587, AUTH is not offered before STARTTLS. A MAIL FROM of a domain the account does not own gets 553.
     * A suppressed recipient gets 550 inside the session, the promise slice 11 made for the Haraka intake.
     */
    public function testSubmissionRefusesAuthBeforeTlsAndSendersTheAccountDoesNotOwn(): void
    {
        $this->notBuilt('M2');
    }

    /**
     * 12. Submit to the bounce address of the fake SES and feed the recorded SNS bounce. The ledger shows
     * hard_bounced, the address is suppressed, and the sender's INBOX holds a multipart/report delivery status
     * notification.
     */
    public function testAHardBounceReachesTheLedgerAndTheSendersInbox(): void
    {
        $this->notBuilt('M2');
    }
}
