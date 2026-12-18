<?php

declare(strict_types=1);

namespace Mailkern\Tests\MailserverE2e;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Tests\Support\SmtpClient;

/**
 * SMTP intake with an API key, against a real mk-mail (M2.8, work item #434; docs/MAILSERVER.md section 5, "Replacing
 * and removing Haraka"): the three promises slice 11 made for Haraka (tests/E2e/SmtpIntakeTest until M2.8), now kept
 * by mk-mail's submission listener on 587. AUTH takes only a key with smtp:send, 250 comes only after the control
 * plane stored the message, and an outage gives a temporary failure. The worker runs here against the fake SES.
 */
final class SmtpIntakeTest extends MailserverLiveCase
{
    use SendingFixtures;

    private int $sequence = 0;

    protected function operatorActor(): Actor
    {
        $user = $this->services->userService()->create(Actor::system(), ['email' => 'op' . (++$this->sequence) . '@example.com', 'name' => 'Operator', 'password' => 'mailkern-e2e-' . bin2hex(random_bytes(8)), 'is_operator' => true]);
        return $this->services->sessionAuth()->actorFor($user, '10.0.0.1');
    }

    private function tenant(string $name): Tenant
    {
        return $this->services->tenantService()->create(Actor::system(), ['name' => $name]);
    }

    /** @param list<string> $scopes @return array{secret: string, id: string} */
    private function key(Tenant $tenant, array $scopes, string $name): array
    {
        $created = $this->services->apiKeyService()->create(Actor::system(), $tenant->publicId, ['name' => $name, 'scopes' => $scopes]);
        return ['secret' => $created['secret'], 'id' => $created['key']->publicId];
    }

    /** A session on 587 after STARTTLS and EHLO again. */
    private function client(): SmtpClient
    {
        $client = new SmtpClient($this->host . ':587');
        self::assertSame(220, $client->greeting['code'], $client->greeting['text']);
        self::assertSame(250, $client->ehlo()['code']);
        self::assertSame(220, $client->startTls()['code']);
        return $client;
    }

    private function signedIn(string $key): SmtpClient
    {
        $client = $this->client();
        $client->ehlo();
        $auth = $client->authPlain('apikey', $key);
        self::assertSame(235, $auth['code'], $auth['text']);
        return $client;
    }

    /**
     * 20. Before STARTTLS, AUTH is not offered. A key with smtp:send signs in with PLAIN and with LOGIN, whatever the
     * user name. A key without the scope, a made-up key and a password that is no key get 535. A key deleted in the API
     * stops signing in at once.
     */
    public function testSmtpAuthAcceptsOnlyAKeyWithTheSmtpScope(): void
    {
        $tenant = $this->tenant('Intake auth');
        $smtp = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-smtp');
        $writer = $this->key($tenant, [Scope::MESSAGES_WRITE, Scope::MESSAGES_READ], 'mailkern-writer');

        $plain = new SmtpClient($this->host . ':587');
        self::assertNotContains('AUTH PLAIN LOGIN', explode("\n", $plain->ehlo()['text']));
        self::assertSame(538, $plain->authPlain('apikey', $smtp['secret'])['code']);
        $plain->quit();

        $client = $this->client();
        $ehlo = $client->ehlo();
        self::assertContains('AUTH PLAIN LOGIN', explode("\n", $ehlo['text']));
        $anonymous = $client->send('MAIL FROM:<news@news-published.example>');
        self::assertSame(530, $anonymous['code']);
        self::assertStringContainsString('Authentication required', $anonymous['text']);
        $noScope = $client->authPlain('apikey', $writer['secret']);
        self::assertSame(535, $noScope['code']);
        self::assertStringContainsString('smtp:send', $noScope['text']);
        self::assertSame(535, $client->authPlain('apikey', 'mk_' . str_repeat('ab', 24))['code']);
        self::assertSame(535, $client->authPlain('apikey', 'not-a-key')['code']);
        $client->quit();

        $client = $this->client();
        $client->ehlo();
        self::assertSame(235, $client->authPlain('anything', $smtp['secret'])['code']);
        self::assertSame(250, $client->send('MAIL FROM:<news@news-published.example>')['code']);
        $client->quit();
        $client = $this->client();
        $client->ehlo();
        self::assertSame(235, $client->authLogin('apikey', $smtp['secret'])['code']);
        $client->quit();

        $this->services->apiKeyService()->delete($this->operatorActor(), $tenant->publicId, $smtp['id']);
        $client = $this->client();
        $client->ehlo();
        self::assertSame(535, $client->authPlain('apikey', $smtp['secret'])['code']);
        $client->quit();
    }

    /**
     * 21. A sender domain the tenant does not send from is refused for good, with the reason, and nothing is stored.
     * A message to two recipients, one only in the envelope, is answered 250 only once one body and a message per
     * recipient are stored, dot-stuffing undone; the worker sends each through the fake SES.
     */
    public function testTheServerAnswers250OnlyAfterTheApiStoredTheMessage(): void
    {
        $tenant = $this->tenant('Intake store');
        $setup = $this->readyToSend($tenant);
        $smtp = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-smtp');
        $client = $this->signedIn($smtp['secret']);

        self::assertSame(250, $client->send('MAIL FROM:<news@unknown.example>')['code']);
        self::assertSame(250, $client->send('RCPT TO:<a@example.org>')['code']);
        $refused = $client->data("From: news@unknown.example\r\nSubject: Refused\r\n\r\nx\r\n");
        self::assertSame(550, $refused['code'], $refused['text']);
        self::assertStringContainsString("unknown.example is not one of this tenant's sending domains", $refused['text']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM messages'));

        self::assertSame(250, $client->send("MAIL FROM:<{$setup['from']}>")['code']);
        self::assertSame(250, $client->send('RCPT TO:<a@example.org>')['code']);
        self::assertSame(250, $client->send('RCPT TO:<hidden@example.net>')['code']);
        $stored = $client->data("From: News <{$setup['from']}>\r\nTo: a@example.org\r\nSubject: Over SMTP\r\n\r\nHello over SMTP.\r\n.A line that starts with a dot.\r\n");
        self::assertSame(250, $stored['code'], $stored['text']);
        self::assertSame(1, preg_match('/^2\.0\.0 Ok: queued as (tr_[A-Z2-7]{26}\.\d+)$/', $stored['text'], $m), $stored['text']);

        // The 250 names a message that is already in the database: one body, a message per recipient, queued.
        $bodyId = (int) $this->db->value('SELECT id FROM message_bodies WHERE idempotency_key = ?', ['mk-mail:' . $m[1]]);
        self::assertGreaterThan(0, $bodyId);
        $rows = $this->db->rows('SELECT state, subject, created_by_type FROM messages WHERE body_id = ? ORDER BY id', [$bodyId]);
        self::assertSame(['queued', 'queued'], array_column($rows, 'state'));
        self::assertSame(['api_key', 'api_key'], array_column($rows, 'created_by_type'));
        self::assertSame('Over SMTP', $rows[0]['subject']);
        $mime = $this->services->messageRepository()->bodyMime($bodyId);
        self::assertStringContainsString("\r\n.A line that starts with a dot.\r\n", $mime, 'dot-stuffing is undone');
        self::assertStringNotContainsString('..A line', $mime);
        self::assertStringContainsString('Received: by ' . $this->host, $mime);
        $detail = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'messages.submitted'"), true);
        self::assertSame(['smtp', 2], [$detail['kind'], $detail['recipients']]);

        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(1))->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(2));
        $this->runDelivery();
        $to = array_map(static fn (array $c): string => $c['args']['Destination']['ToAddresses'][0], $this->aws->calls);
        sort($to);
        self::assertSame(['a@example.org', 'hidden@example.net'], $to);
        self::assertSame(['accepted', 'accepted'], array_map('strval', $this->db->column('SELECT state FROM messages WHERE body_id = ?', [$bodyId])));
        $client->quit();
    }

    /**
     * 22. The control plane goes away mid-session: the message gets a temporary failure and nothing is kept, and a
     * login gets "try again later", never "wrong password". Once it is back, the client's retry is stored once.
     */
    public function testAnApiOutageGivesATemporaryFailureNotALostMessage(): void
    {
        $tenant = $this->tenant('Intake outage');
        $setup = $this->readyToSend($tenant);
        $smtp = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-smtp');
        $client = $this->signedIn($smtp['secret']);
        $message = "From: {$setup['from']}\r\nSubject: Through an outage\r\n\r\nStill here.\r\n";

        self::assertSame(250, $client->send("MAIL FROM:<{$setup['from']}>")['code']);
        self::assertSame(250, $client->send('RCPT TO:<a@example.org>')['code']);
        self::stopApi();
        try {
            $down = $client->data($message);
            self::assertSame(451, $down['code'], $down['text']);
            self::assertStringContainsString('4.3.0', $down['text']);
            self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM messages'));

            $other = $this->client();
            $other->ehlo();
            self::assertSame(454, $other->authPlain('apikey', $smtp['secret'])['code']);
            $other->quit();
        } finally {
            self::startApi();
        }

        self::assertSame(250, $client->send("MAIL FROM:<{$setup['from']}>")['code']);
        self::assertSame(250, $client->send('RCPT TO:<a@example.org>')['code']);
        $retried = $client->data($message);
        self::assertSame(250, $retried['code'], $retried['text']);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM messages'));
        self::assertSame('Through an outage', (string) $this->db->value('SELECT subject FROM messages'));
        $client->quit();
    }
}
