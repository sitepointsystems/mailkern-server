<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Support\SmtpClient;

/**
 * The tenant's spam policy against a real mk-mail (M1.11 part 2, work item #528; docs/MAILSERVER.md section 8, test
 * 19, which is test 5 without the quarantine list, which comes with #529): each tenant's policy is set through the service before
 * mk-mail first asks about its mailbox (it keeps an answer for 60 s), and a GTUBE message is sent over port 25.
 */
final class SpamPolicyLiveTest extends MailserverLiveCase
{
    private function gtubeMessage(string $to): string
    {
        // built from two parts, so this file holds no string a scanner reading it would score
        $gtube = 'XJS*C4JDBQADN1.NSBN3*2IDNEN*' . 'GTUBE-STANDARD-ANTI-UBE-TEST-EMAIL*C.34X';
        return "From: sender@sender.mailkern-e2e.example\r\nTo: $to\r\nDate: " . gmdate('D, j M Y H:i:s') . " +0000\r\n"
            . 'Message-ID: <' . bin2hex(random_bytes(8)) . "@sender.mailkern-e2e.example>\r\nSubject: policy\r\n\r\n$gtube\r\n";
    }

    /** @param array{tag: int|float|null, quarantine: int|float|null, reject: int|float|null}|null $policy */
    private function policyTenant(string $domain, ?array $policy): array
    {
        $t = $this->tenantWithMailboxes($domain, "Policy $domain", ['one']);
        if ($policy !== null) {
            $this->services->spamPolicyService()->update(Actor::system(), $t['tenant'], 0, $policy);
        }
        return $t;
    }

    /** @param list<string> $to @return array{code: int, text: string} the answer to DATA */
    private function send(array $to, string $message): array
    {
        $smtp = new SmtpClient($this->host . ':25');
        self::assertSame(250, $smtp->ehlo('sender.mailkern-e2e.example')['code']);
        self::assertSame(250, $smtp->send('MAIL FROM:<sender@sender.mailkern-e2e.example>')['code']);
        foreach ($to as $rcpt) {
            $r = $smtp->send("RCPT TO:<$rcpt>");
            self::assertSame(250, $r['code'], $r['text']);
        }
        $data = $smtp->data($message);
        $smtp->quit();
        return $data;
    }

    /** @param array{tenant: string, store: string, mailboxes: list<array{address: string, password: string, store: string}>} $t */
    private function quarantined(array $t): array
    {
        return $this->filesUnder("{$this->store}/tenants/{$t['store']}/quarantine");
    }

    /**
     * 19. Each tenant's policy decides for its own copy; a message to a tenant that tags and one that rejects is taken,
     * tagged for the first and quarantined for the second.
     */
    public function testEachTenantsPolicyDecidesAndMixedRecipientsAreQuarantined(): void
    {
        $tagOnly = $this->policyTenant('spam-tag.mailkern-e2e.example', ['tag' => 5, 'quarantine' => null, 'reject' => null]);
        $held = $this->policyTenant('spam-held.mailkern-e2e.example', ['tag' => 5, 'quarantine' => 10, 'reject' => null]);
        $defaults = $this->policyTenant('spam-default.mailkern-e2e.example', null);
        $mixedTag = $this->policyTenant('spam-mixed-tag.mailkern-e2e.example', ['tag' => 5, 'quarantine' => null, 'reject' => null]);
        $mixedReject = $this->policyTenant('spam-mixed-reject.mailkern-e2e.example', null);

        // tag only: stored, marked
        $one = $tagOnly['mailboxes'][0];
        $r = $this->send([$one['address']], $this->gtubeMessage($one['address']));
        self::assertSame(250, $r['code'], $r['text']);
        $this->waitFor(fn (): bool => $this->storedMessages($tagOnly['store'], $one['store']) !== [], 'the tagged message in the store');
        self::assertStringContainsString('X-Mailkern-Spam: yes, score=1000.0', (string) file_get_contents($this->storedMessages($tagOnly['store'], $one['store'])[0]));

        // quarantine on, reject off: in no folder, held for the tenant
        $one = $held['mailboxes'][0];
        $r = $this->send([$one['address']], $this->gtubeMessage($one['address']));
        self::assertSame(250, $r['code'], $r['text']);
        $this->waitFor(fn (): bool => $this->quarantined($held) !== [], 'the held message in the quarantine');
        self::assertSame([], $this->storedMessages($held['store'], $one['store']));

        // the defaults reject: 550 5.7.1 naming the trace, nothing stored or held
        $one = $defaults['mailboxes'][0];
        $r = $this->send([$one['address']], $this->gtubeMessage($one['address']));
        self::assertSame(550, $r['code'], $r['text']);
        self::assertStringContainsString('5.7.1', $r['text']);
        self::assertStringContainsString('tr_', $r['text']);
        usleep(500_000);
        self::assertSame([[], []], [$this->storedMessages($defaults['store'], $one['store']), $this->quarantined($defaults)]);

        // one message to a tenant that tags and one that rejects: taken, tagged for one, quarantined for the other
        $a = $mixedTag['mailboxes'][0];
        $b = $mixedReject['mailboxes'][0];
        $r = $this->send([$a['address'], $b['address']], $this->gtubeMessage($a['address']));
        self::assertSame(250, $r['code'], $r['text']);
        $this->waitFor(fn (): bool => $this->storedMessages($mixedTag['store'], $a['store']) !== [] && $this->quarantined($mixedReject) !== [], 'both copies');
        self::assertSame([[], []], [$this->quarantined($mixedTag), $this->storedMessages($mixedReject['store'], $b['store'])]);
        self::assertStringContainsString('X-Mailkern-Spam: yes', (string) file_get_contents($this->storedMessages($mixedTag['store'], $a['store'])[0]));
    }
}
