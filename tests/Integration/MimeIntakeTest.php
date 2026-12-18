<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Scope;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;
use Mailkern\Usage\UsageRecorder;

/**
 * SMTP intake (slice 11), the part behind POST /v1/smtp/messages: what the SMTP server hands over (the envelope
 * and the message as the client sent it) is stored like a raw MIME submission, for the signing-in key's own tenant.
 */
final class MimeIntakeTest extends AppTestCase
{
    use SendingFixtures;

    public function testEachRecipientBecomesOneMessageSharingOneBody(): void
    {
        $tenant = $this->tenant();
        $setup = $this->readyToSend($tenant);
        $key = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-smtp');
        $raw = "From: News <{$setup['from']}>\r\nTo: a@example.org\r\nBcc: hidden@example.net\r\nSubject: Over SMTP\r\n\r\nHello over SMTP.\r\n";

        $result = $this->services->smtpService()->submit($key['actor'], ['from' => $setup['from'], 'to' => ['a@example.org', 'b@example.org', 'hidden@example.net'], 'raw' => $raw]);

        self::assertTrue($result['created']);
        self::assertCount(3, $result['messages']);
        $rows = $this->db->rows('SELECT body_id, state, subject FROM messages WHERE tenant_id = ? ORDER BY id', [$tenant->id]);
        self::assertCount(3, $rows);
        self::assertCount(1, array_unique(array_column($rows, 'body_id')), 'one stored body for all three');
        self::assertSame(['queued'], array_values(array_unique(array_column($rows, 'state'))));
        self::assertSame('Over SMTP', $rows[0]['subject']);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM message_bodies WHERE tenant_id = ?', [$tenant->id]));
        self::assertSame(3, (int) $this->db->value("SELECT COUNT(*) FROM jobs WHERE type = 'message.dispatch'"));

        // The stored MIME is the client's, with a Message-ID and a Date added and the Bcc header gone.
        $mime = $this->services->messageRepository()->bodyMime((int) $rows[0]['body_id']);
        self::assertStringContainsString("Subject: Over SMTP\r\n", $mime);
        self::assertStringContainsString('Hello over SMTP.', $mime);
        self::assertStringNotContainsString('Bcc:', $mime);
        self::assertMatchesRegularExpression('/^Message-ID: <sub_[0-9A-Z]{26}@news-published\.example>\r\n/m', $mime);
        self::assertMatchesRegularExpression('/^Date: /m', $mime);

        // Audited as an SMTP submission, counted as three SMTP messages, and not as messages accepted yet.
        $detail = json_decode((string) $this->db->value("SELECT detail FROM audit_events WHERE action = 'messages.submitted'"), true);
        self::assertSame(['smtp', 3, 3], [$detail['kind'], $detail['recipients'], $detail['queued']]);
        self::assertSame(3, $this->services->usageRecorder()->count($tenant->id, UsageRecorder::SMTP_MESSAGES, '2026-12-03'));
        self::assertSame(0, $this->services->usageRecorder()->count($tenant->id, UsageRecorder::ACCEPTED, '2026-12-03'));

        // Each goes out on its own, the body shared, to its own envelope recipient.
        $this->aws->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(1))
            ->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(2))
            ->expect(SesApi::SES, 'SendEmail', RecordingSesClient::sent(3));
        $this->runDelivery();
        $to = array_map(static fn (array $c): string => $c['args']['Destination']['ToAddresses'][0], $this->aws->calls);
        sort($to);
        self::assertSame(['a@example.org', 'b@example.org', 'hidden@example.net'], $to);
    }

    public function testASuppressedRecipientIsStoredAsSuppressedAndTheOthersGo(): void
    {
        $tenant = $this->tenant();
        $setup = $this->readyToSend($tenant);
        $this->services->suppressionService()->create($this->operatorActor(), $tenant->publicId, ['email' => 'gone@example.org']);
        $key = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-smtp');

        $result = $this->services->smtpService()->submit($key['actor'], ['from' => $setup['from'], 'to' => ['gone@example.org', 'ok@example.org'], 'raw' => "From: {$setup['from']}\r\nSubject: Two\r\n\r\nx"]);

        self::assertSame(['suppressed', 'queued'], array_map(static fn ($m): string => $m->state, $result['messages']));
        self::assertSame(2, $this->services->usageRecorder()->count($tenant->id, UsageRecorder::SMTP_MESSAGES, '2026-12-03'), 'both were taken over SMTP');
    }

    public function testTheKeyNeedsSmtpSendNotMessagesWriteAndSendsOnlyForItsOwnTenant(): void
    {
        $tenant = $this->tenant();
        $setup = $this->readyToSend($tenant);
        $input = ['from' => $setup['from'], 'to' => ['a@example.org'], 'raw' => "From: {$setup['from']}\r\n\r\nx"];

        $writer = $this->key($tenant, [Scope::MESSAGES_WRITE], 'mailkern-writer');
        $this->assertFailure(fn () => $this->services->smtpService()->submit($writer['actor'], $input), 403, 'missing_scope');

        // A person (an operator, even) has no key: SMTP signs in with one.
        $this->assertFailure(fn () => $this->services->smtpService()->submit($this->operatorActor(), $input), 403, 'api_key_required');

        // A key of another tenant cannot send from this tenant's domain: it is not one of its own.
        $other = $this->tenant('Other');
        $theirs = $this->key($other, [Scope::SMTP_SEND], 'mailkern-theirs');
        $this->assertFailure(fn () => $this->services->smtpService()->submit($theirs['actor'], $input), 422, 'validation_failed');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM messages'));
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM usage_daily WHERE metric = ?', [UsageRecorder::SMTP_MESSAGES]));
    }

    public function testTheRulesOfARawSubmissionHoldAndOnlyTheEnvelopeIsTaken(): void
    {
        $tenant = $this->tenant();
        $setup = $this->readyToSend($tenant);
        $key = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-smtp');

        // The From header on another domain than MAIL FROM.
        $this->assertFailure(fn () => $this->services->smtpService()->submit($key['actor'], ['from' => $setup['from'], 'to' => ['a@example.org'], 'raw' => "From: x@other.example\r\n\r\nx"]), 422, 'validation_failed');
        // More than 50 recipients.
        $many = array_map(static fn (int $i): string => "r$i@example.org", range(1, 51));
        $this->assertFailure(fn () => $this->services->smtpService()->submit($key['actor'], ['from' => $setup['from'], 'to' => $many, 'raw' => "From: {$setup['from']}\r\n\r\nx"]), 422, 'validation_failed');

        // Tags or a schedule cannot ride along: SMTP has neither, so they are dropped, never applied.
        $result = $this->services->smtpService()->submit($key['actor'], ['from' => $setup['from'], 'to' => ['a@example.org'], 'raw' => "From: {$setup['from']}\r\n\r\nx", 'scheduled_at' => '2026-12-10T10:00:00Z', 'tags' => ['a' => 'b']]);
        self::assertNull($result['messages'][0]->scheduledAt);
        self::assertSame([], $result['messages'][0]->tags);
    }

    public function testASuspendedTenantIsRefusedWithAConflictTheIntakeTurnsIntoATemporaryFailure(): void
    {
        $tenant = $this->tenant();
        $setup = $this->readyToSend($tenant);
        $key = $this->key($tenant, [Scope::SMTP_SEND], 'mailkern-smtp');
        $this->services->tenantService()->update($this->operatorActor(), $tenant->publicId, $this->services->tenantRepository()->find($tenant->publicId)?->version, ['status' => 'suspended']);

        $this->assertFailure(fn () => $this->services->smtpService()->submit($key['actor'], ['from' => $setup['from'], 'to' => ['a@example.org'], 'raw' => "From: {$setup['from']}\r\n\r\nx"]), 409, 'sending_blocked');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM messages'));
    }

    private function assertFailure(\Closure $call, int $status, string $code): void
    {
        try {
            $call();
        } catch (Failure $failure) {
            self::assertSame([$status, $code], [$failure->status, $failure->problem()['code'] ?? null], json_encode($failure->problem()));
            return;
        }
        self::fail("Expected $status $code.");
    }
}
