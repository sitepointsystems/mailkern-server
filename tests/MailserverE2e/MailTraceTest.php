<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

/** The mail trace (docs/MAILSERVER.md, sections 3 and 8, test 9). */
final class MailTraceTest extends MailserverSpecCase
{
    /**
     * 9. Send one message, read it over IMAP, then delete it. GET /v1/tenants/{tenant}/mail-traces/{trace} and the
     * MCP tool mail_trace_get both show, in order and each with a time stamp: connected, tls, helo, spf, rcpt,
     * data_received, dkim, dmarc, spam_verdict, accepted, stored, read, deleted. No event carries the body, and
     * the addresses appear only as the API decrypts them for this tenant.
     */
    public function testTheTraceFollowsOneMessageFromConnectionToRead(): void
    {
        $this->notBuilt('M1');
    }
}
