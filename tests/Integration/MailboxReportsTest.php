<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\InternalApi;
use Mailkern\MailServer\Mailbox;
use Mailkern\MailServer\MailboxReports;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeSns;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FeedbackFixtures;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * Delivery reports for mailbox senders (M2.5, work item #431): a message a mailbox sent that hard-bounced, was
 * rejected or is delayed a day later gets one report, which mk-mail fetches over /internal/v1/reports and confirms.
 * Messages from people and API keys get none, and a report whose mailbox is gone is closed.
 */
final class MailboxReportsTest extends AppTestCase
{
    use SendingFixtures;
    use FeedbackFixtures;

    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';

    private Tenant $tenant;
    /** @var array{connection: string, connection_id: int, domain: string, domain_id: int, from: string} */
    private array $setup;
    private Mailbox $mailbox;
    private int $sends = 0;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $this->tenant = $this->tenant('Report tenant');
        $this->setup = $this->readyToSend($this->tenant);
        $this->useFakeSns();
        $directory = $this->services->mailDirectory();
        $directory->addDomain($this->tenant, 'news-published.example', Actor::system());
        $this->mailbox = $directory->addMailbox($this->tenant, 'one@news-published.example', 'mailkern-mailbox-password', Actor::system(), null, null, ['imap', 'smtp']);
    }

    /** Sends one message from the mailbox through the pipeline. @return array{id: string, ses_id: string} */
    private function sendFromMailbox(string $to): array
    {
        $this->sends++;
        $actor = Actor::mailbox($this->mailbox->id, $this->mailbox->publicId, $this->mailbox->address, $this->tenant->id, $this->tenant->publicId);
        $raw = "From: one@news-published.example\r\nTo: $to\r\nSubject: mailkern report test\r\n\r\nHello.\r\n";
        $sent = $this->services->messageService()->sendFromMailbox($actor, ['from' => 'one@news-published.example', 'to' => [$to], 'raw' => $raw], sprintf('mk-mail:tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.%d', $this->sends));
        $id = $sent['messages'][0]->publicId;
        $sesId = RecordingSesClient::messageId(2000 + $this->sends);
        $this->aws->expect(SesApi::SES, 'SendEmail', ['MessageId' => $sesId]);
        $this->services->dispatcher()->dispatch($this->messageId($id), 'test-worker');
        self::assertSame('accepted', $this->messageRow($id)['state']);
        return ['id' => $id, 'ses_id' => $sesId];
    }

    /** @param array<string, string> $query */
    private function internal(string $method, string $path, array $query = []): Response
    {
        return $this->services->httpKernel()->handle(new Request($method, $path, 'int-' . bin2hex(random_bytes(4)), ['authorization' => 'Bearer ' . self::TOKEN], $query, '', [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
    }

    /** @return list<array<string, mixed>> */
    private function waiting(): array
    {
        $this->services->outboxDispatcher()->dispatchBatch();
        $r = $this->internal('GET', '/internal/v1/reports');
        self::assertSame(200, $r->status, $r->body);
        $op = (new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml'))->operation('internalReports');
        self::assertSame([], (new SchemaValidator())->errors(json_decode($r->body, false, 512, JSON_THROW_ON_ERROR), $op->responses['200'] ?? []), $r->body);
        return $r->data()['reports'];
    }

    public function testAHardBounceIsReportedOnceAndConfirmed(): void
    {
        $sent = $this->sendFromMailbox('gone@example.org');
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Bounce', $sent['ses_id'], $sent['id'], 'gone@example.org'));
        $reports = $this->waiting();
        self::assertCount(1, $reports);
        $report = $reports[0];
        self::assertSame(['failed', 'one@news-published.example', 'gone@example.org', '5.1.1', 'smtp; 550 5.1.1 user unknown'], [$report['kind'], $report['mailbox'], $report['recipient'], $report['status'], $report['diagnostic']]);
        self::assertSame($sent['id'], $report['message']['id']);
        self::assertSame('mailkern report test', $report['message']['subject']);
        self::assertStringStartsWith('<', $report['message']['message_id']);
        self::assertStringContainsString("Subject: mailkern report test\r\n", (string) $report['headers']);
        self::assertStringNotContainsString('Hello.', (string) $report['headers']);

        // the same bounce again, or redelivered by the outbox: still one
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Bounce', $sent['ses_id'], $sent['id'], 'gone@example.org'), 'mailkern-test-sns-again');
        self::assertCount(1, $this->waiting());
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_reports'));

        self::assertSame(204, $this->internal('POST', '/internal/v1/reports/' . $report['id'] . '/done')->status);
        self::assertSame(204, $this->internal('POST', '/internal/v1/reports/' . $report['id'] . '/done')->status);
        self::assertSame([], $this->waiting());
        foreach (['rpt_00000000000000000000000000', 'not-an-id'] as $unknown) {
            $no = $this->internal('POST', '/internal/v1/reports/' . $unknown . '/done');
            self::assertSame([404, 'not_found'], [$no->status, $no->data()['code']]);
        }
        $bad = $this->internal('GET', '/internal/v1/reports', ['limit' => '51']);
        self::assertSame(422, $bad->status);
    }

    public function testARejectionIsReportedAndAComplaintOrDeliveryIsNot(): void
    {
        $rejected = $this->sendFromMailbox('bad@example.org');
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Reject', $rejected['ses_id'], $rejected['id'], 'bad@example.org'));
        $fine = $this->sendFromMailbox('fine@example.org');
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Delivery', $fine['ses_id'], $fine['id'], 'fine@example.org'));
        $angry = $this->sendFromMailbox('angry@example.org');
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Complaint', $angry['ses_id'], $angry['id'], 'angry@example.org'));
        $reports = $this->waiting();
        self::assertSame([['bad@example.org', 'failed', '5.0.0', 'Bad content']], array_map(static fn (array $r): array => [$r['recipient'], $r['kind'], $r['status'], $r['diagnostic']], $reports));
    }

    public function testADelayIsReportedOnlyADayAfterSending(): void
    {
        $sent = $this->sendFromMailbox('slow@example.org');
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('DeliveryDelay', $sent['ses_id'], $sent['id'], 'slow@example.org'));
        self::assertSame([], $this->waiting(), 'A delay in the first day is not reported.');
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('DeliveryDelay', $sent['ses_id'], $sent['id'], 'slow@example.org', ['deliveryDelay' => ['timestamp' => '2026-12-04T12:30:00.000Z']]), 'mailkern-test-sns-late');
        $reports = $this->waiting();
        self::assertSame([['delayed', '4.0.0', 'MailboxFull']], array_map(static fn (array $r): array => [$r['kind'], $r['status'], $r['diagnostic']], $reports));
        // then the bounce: a failed report besides the delayed one
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Bounce', $sent['ses_id'], $sent['id'], 'slow@example.org'));
        self::assertSame(['delayed', 'failed'], array_column($this->waiting(), 'kind'));
    }

    public function testMessagesFromPeopleAndApiKeysGetNoReport(): void
    {
        $owner = $this->actorFor($this->member($this->tenant, 'owner', 'owner@example.com'));
        $byPerson = $this->sendOne($owner, $this->tenant, 'gone@example.org');
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Bounce', $byPerson['ses_id'], $byPerson['id'], 'gone@example.org'));
        $key = $this->key($this->tenant)['actor'];
        $byKey = $this->sendOne($key, $this->tenant, 'gone2@example.org');
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Bounce', $byKey['ses_id'], $byKey['id'], 'gone2@example.org'));
        self::assertSame([], $this->waiting());
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_reports'));
    }

    public function testAReportForADeletedMailboxIsClosed(): void
    {
        $sent = $this->sendFromMailbox('gone@example.org');
        $this->feedback($this->setup['connection_id'], FakeSns::sesEvent('Bounce', $sent['ses_id'], $sent['id'], 'gone@example.org'));
        $this->services->outboxDispatcher()->dispatchBatch();
        $this->services->mailboxService()->delete($this->operatorActor(), $this->tenant->publicId, $this->mailbox->publicId);
        self::assertSame([], $this->waiting());
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM mailbox_reports WHERE done_at IS NOT NULL'));
    }

    public function testExplain(): void
    {
        self::assertSame(['5.0.0', 'Permanent General'], MailboxReports::explain('message.hard_bounced', ['bounce_type' => 'Permanent', 'bounce_subtype' => 'General', 'recipients' => [['status' => '4.4.7', 'diagnostic' => '']]]));
        self::assertSame(['5.0.0', 'The message could not be sent (provider_timeout).'], MailboxReports::explain('message.failed', ['reason' => 'provider_timeout', 'detail' => 'internal text']));
        self::assertSame(['5.0.0', 'The message could not be sent (failed).'], MailboxReports::explain('message.failed', ['reason' => 'Bad; text']));
        self::assertSame(['4.0.0', null], MailboxReports::explain('message.delayed', []));
    }
}
