<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\InternalApi;
use Mailkern\MailServer\Mailbox;
use Mailkern\MailServer\SendLimits;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * Per-mailbox send limits and the pause for sending (M2.6, work item #432; docs/MAILSERVER.md section 6): what a
 * mailbox hands to POST /internal/v1/outbound is counted per UTC hour and day; a submission that does not fit is
 * refused with 429 (SMTP 452), and a mailbox that hits its hourly limit three hours running, or writes to more than
 * 200 new recipients in an hour, is paused for sending (403, SMTP 550) until a person resumes it. It still logs in.
 */
final class SendLimitsTest extends AppTestCase
{
    use SendingFixtures;

    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string MAILBOX_PASSWORD = 'mailkern-mailbox-password';
    private const string MESSAGE = "From: one@news-published.example\r\nTo: friend@example.net\r\nSubject: mailkern limits\r\n\r\nmailkern-body-text\r\n";

    private Tenant $tenant;
    private Mailbox $mailbox;
    private Actor $operator;
    private int $trace = 0;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $this->tenant = $this->tenant('Limits tenant');
        $this->readyToSend($this->tenant);
        $directory = $this->services->mailDirectory();
        $directory->addDomain($this->tenant, 'news-published.example', Actor::system());
        $this->mailbox = $directory->addMailbox($this->tenant, 'one@news-published.example', self::MAILBOX_PASSWORD, Actor::system(), null, null, ['imap', 'smtp']);
        $this->operator = $this->operatorActor();
    }

    /** @param list<string> $to */
    private function submit(array $to, ?string $trace = null): Response
    {
        $trace ??= sprintf('tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.%d', ++$this->trace);
        $r = $this->services->httpKernel()->handle(new Request('POST', '/internal/v1/outbound', 'int-' . bin2hex(random_bytes(4)), [
            'authorization' => 'Bearer ' . self::TOKEN,
            'content-type' => 'message/rfc822',
            'mailkern-account' => 'one@news-published.example',
            'mailkern-mail-from' => 'one@news-published.example',
            'mailkern-rcpt-to' => implode(',', $to),
            'mailkern-trace-id' => $trace,
        ], [], self::MESSAGE, [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
        $op = (new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml'))->operation('internalOutbound');
        self::assertArrayHasKey((string) $r->status, $op->responses, $r->body);
        self::assertSame([], (new SchemaValidator())->errors(json_decode($r->body, false, 512, JSON_THROW_ON_ERROR), $op->responses[(string) $r->status] ?? []), $r->body);
        return $r;
    }

    /** @return list<string> */
    private static function recipients(int $from, int $count): array
    {
        return array_map(static fn (int $i): string => "mailkern-r$i@example.net", range($from, $from + $count - 1));
    }

    /** @param array<string, mixed> $input */
    private function update(array $input): array
    {
        $now = $this->services->mailboxService()->get($this->operator, $this->tenant->publicId, $this->mailbox->publicId);
        return $this->services->mailboxService()->update($this->operator, $this->tenant->publicId, $this->mailbox->publicId, $now->version, $input)->toApi($this->tenant->publicId);
    }

    private function messages(): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE tenant_id = ?', [$this->tenant->id]);
    }

    /** @return list<array{action: string, actor_type: string, detail: string}> */
    private function audit(string $like): array
    {
        return $this->db->rows('SELECT action, actor_type, detail FROM audit_events WHERE tenant_id = ? AND action LIKE ? ORDER BY id', [$this->tenant->id, $like]);
    }

    public function testDefaultsAndTheirChecks(): void
    {
        $shown = $this->services->mailboxService()->get($this->operator, $this->tenant->publicId, $this->mailbox->publicId)->toApi($this->tenant->publicId);
        self::assertSame(['per_hour' => SendLimits::DEFAULT_PER_HOUR, 'per_day' => SendLimits::DEFAULT_PER_DAY], $shown['send_limits']);
        self::assertSame([false, null, null], [$shown['sending_paused'], $shown['sending_paused_at'], $shown['sending_paused_reason']]);

        self::assertSame(['per_hour' => 40, 'per_day' => 2000], $this->update(['send_limits' => ['per_hour' => 40]])['send_limits']);
        self::assertSame(['per_hour' => 500, 'per_day' => 2000], $this->update(['send_limits' => ['per_hour' => null]])['send_limits'], 'null is the default');
        foreach ([
            'zero' => [['per_hour' => 0], '/send_limits/per_hour'],
            'too high' => [['per_day' => SendLimits::MAX_PER_DAY + 1], '/send_limits/per_day'],
            'not a number' => [['per_hour' => '10'], '/send_limits/per_hour'],
            'unknown member' => [['per_week' => 10], '/send_limits/per_week'],
            'hour above day' => [['per_hour' => 300, 'per_day' => 200], '/send_limits/per_hour'],
        ] as $name => [$limits, $pointer]) {
            try {
                $this->update(['send_limits' => $limits]);
                self::fail("$name was accepted");
            } catch (Failure $e) {
                self::assertSame(422, $e->status, $name);
                self::assertStringContainsString($pointer, json_encode($e->problem(), JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES), $name);
            }
        }
    }

    public function testTheHourlyAndDailyLimitsRefuseForNow(): void
    {
        $this->update(['send_limits' => ['per_hour' => 3, 'per_day' => 5]]);
        self::assertSame(201, $this->submit(self::recipients(1, 2))->status);
        $no = $this->submit(self::recipients(3, 2));
        self::assertSame([429, 'send_limit'], [$no->status, $no->data()['code']], $no->body);
        self::assertStringContainsString('3 recipients an hour and has sent to 2 this hour', (string) $no->data()['detail']);
        self::assertSame(2, $this->messages(), 'a refused submission stores nothing');
        self::assertSame(201, $this->submit(self::recipients(3, 1))->status, 'one more fits the hour');
        // the same trace again is the same submission, not counted a second time
        $again = $this->submit(self::recipients(3, 1), 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.' . $this->trace);
        self::assertSame([201, false], [$again->status, $again->data()['created']], $again->body);

        $this->clock->advance('PT1H');
        self::assertSame(201, $this->submit(self::recipients(4, 2))->status);
        $day = $this->submit(self::recipients(6, 1));
        self::assertSame([429, 'send_limit'], [$day->status, $day->data()['code']], $day->body);
        self::assertStringContainsString('5 recipients a day and has sent to 5 today', (string) $day->data()['detail']);

        // the next UTC day starts afresh; nothing was paused by the refusals of two separate hours
        $this->clock->set(new \DateTimeImmutable('2026-12-04 00:05:00', new \DateTimeZone('UTC')));
        self::assertSame(201, $this->submit(self::recipients(6, 1))->status);
        self::assertSame([], $this->audit('mailbox.sending_paused'));
    }

    public function testThreeHoursAtTheLimitPauseTheMailboxUntilAPersonResumesIt(): void
    {
        $this->update(['send_limits' => ['per_hour' => 1, 'per_day' => 100]]);
        foreach ([1, 2] as $hour) {
            self::assertSame(201, $this->submit(self::recipients($hour * 10, 1))->status);
            self::assertSame(429, $this->submit(self::recipients($hour * 10 + 1, 1))->status, "hour $hour");
            $this->clock->advance('PT1H');
        }
        self::assertSame(201, $this->submit(self::recipients(30, 1))->status);
        $paused = $this->submit(self::recipients(31, 1));
        self::assertSame([403, 'sending_paused'], [$paused->status, $paused->data()['code']], $paused->body);
        self::assertStringContainsString('reached its limit of 1 recipients an hour in 3 hours running', (string) $paused->data()['detail']);

        $shown = $this->services->mailboxService()->get($this->operator, $this->tenant->publicId, $this->mailbox->publicId)->toApi($this->tenant->publicId);
        self::assertTrue($shown['sending_paused']);
        self::assertSame('2026-12-03T14:00:00.000Z', $shown['sending_paused_at']);
        self::assertSame('active', $shown['state'], 'the mailbox itself is not paused');
        $events = $this->audit('mailbox.sending_%');
        self::assertCount(1, $events);
        self::assertSame(['mailbox.sending_paused', 'system'], [$events[0]['action'], $events[0]['actor_type']]);

        // paused: nothing goes out, not even in a new hour; logging in and reading still work
        $this->clock->advance('PT1H');
        $still = $this->submit(self::recipients(40, 1));
        self::assertSame([403, 'sending_paused'], [$still->status, $still->data()['code']]);
        self::assertSame('active', $this->services->mailDirectory()->authenticate('one@news-published.example', self::MAILBOX_PASSWORD, 'imap')->state);

        // a person resumes it: the earlier hours no longer count towards a pause, the limit still does
        $resumed = $this->update(['sending_paused' => false]);
        self::assertSame([false, null, null], [$resumed['sending_paused'], $resumed['sending_paused_at'], $resumed['sending_paused_reason']]);
        self::assertSame(['mailbox.sending_paused', 'mailbox.sending_resumed'], array_column($this->audit('mailbox.sending_%'), 'action'));
        self::assertSame(201, $this->submit(self::recipients(41, 1))->status);
        self::assertSame(429, $this->submit(self::recipients(42, 1))->status, 'one hour at the limit after the resume is not three');

        // a person can pause it too, and says so
        $manual = $this->update(['sending_paused' => true]);
        self::assertTrue($manual['sending_paused']);
        self::assertStringStartsWith('paused by ', (string) $manual['sending_paused_reason']);
        self::assertSame(403, $this->submit(self::recipients(43, 1))->status);
    }

    public function testMoreThan200NewRecipientsInAnHourPauseTheMailbox(): void
    {
        $this->update(['send_limits' => ['per_hour' => 1000, 'per_day' => 5000]]);
        foreach ([0, 1, 2, 3] as $batch) {
            self::assertSame(201, $this->submit(self::recipients(1 + $batch * 50, 50))->status, "batch $batch");
        }
        // recipients it wrote to before are not new
        self::assertSame(201, $this->submit(self::recipients(1, 50))->status);
        $paused = $this->submit(['mailkern-r1@example.net', 'mailkern-new@example.net']);
        self::assertSame([403, 'sending_paused'], [$paused->status, $paused->data()['code']], $paused->body);
        self::assertStringContainsString('more than 200 new recipients in one hour', (string) $paused->data()['detail']);
        self::assertSame(250, $this->messages(), 'the submission that crossed is not sent');
    }

    public function testASendThatFailsIsNotCounted(): void
    {
        $this->update(['send_limits' => ['per_hour' => 2, 'per_day' => 10]]);
        // the header From on another domain: the sending path refuses it after the limits counted it
        $forged = $this->services->httpKernel()->handle(new Request('POST', '/internal/v1/outbound', 'int-x', [
            'authorization' => 'Bearer ' . self::TOKEN,
            'content-type' => 'message/rfc822',
            'mailkern-account' => 'one@news-published.example',
            'mailkern-mail-from' => 'one@news-published.example',
            'mailkern-rcpt-to' => 'mailkern-a@example.net,mailkern-b@example.net',
            'mailkern-trace-id' => 'tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.900',
        ], [], str_replace('From: one@news-published.example', 'From: boss@other.example', self::MESSAGE), [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
        self::assertSame(422, $forged->status, $forged->body);
        self::assertSame(201, $this->submit(self::recipients(1, 2))->status, 'the failed send took its count back');
    }
}
