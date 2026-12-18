<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

/** The spam check (docs/MAILSERVER.md, sections 4 and 8, tests 4 and 5; test 16 is JunkTrainingLiveTest). */
final class SpamCheckTest extends MailserverSpecCase
{
    /**
     * 4. Send a well-formed message from a test-zone domain whose SPF passes. Expect 250, delivery to INBOX,
     * the header X-Mailkern-Spam: no, and a spam_verdict trace event below the tenant's threshold with the
     * list of rules that fired and their scores.
     */
    public function testAHamMessageIsAcceptedWithAHamVerdict(): void
    {
        $this->notBuilt('M1');
    }

    /**
     * 5. For each policy, set it on the tenant through the API and send a message whose body carries the GTUBE
     * string. Tag: stored in Junk with X-Mailkern-Spam: yes. Quarantine: in no folder and in the tenant's
     * quarantine list. Reject: 550 5.7.1 naming the trace id, nothing stored. In every case the trace's
     * spam_verdict lists GTUBE with the score 1000.
     */
    public function testAGtubeMessageIsHandledByTheTenantsPolicy(): void
    {
        $this->notBuilt('M1');
    }
}
