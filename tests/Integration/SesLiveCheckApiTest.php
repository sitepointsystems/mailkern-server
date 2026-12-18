<?php

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Http\Request;
use Mailkern\LiveCheck\ApiClient;
use Mailkern\LiveCheck\ApiKeySecret;
use Mailkern\LiveCheck\Http;
use Mailkern\LiveCheck\HttpReply;
use Mailkern\LiveCheck\Masker;
use Mailkern\LiveCheck\Options;
use Mailkern\LiveCheck\Recipients;
use Mailkern\LiveCheck\Report;
use Mailkern\LiveCheck\SesLiveCheck;
use Mailkern\LiveCheck\Waiter;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeSns;
use Mailkern\Tests\Fakes\FakeWebhookHttp;
use Mailkern\Tests\Fakes\RecordingSesClient;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FeedbackFixtures;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * bin/ses-live-check's whole sequence against the real API (work item #21), with no live call: the requests go
 * into Mailkern's own HTTP kernel, SES is the recorded fake and its feedback comes through the fake SNS, which
 * answers the way SES's mailbox simulator does (success: delivered; bounce: a hard bounce; complaint: delivered,
 * then a complaint). So the API answers the check reads are the real ones, shapes and all.
 */
final class SesLiveCheckApiTest extends AppTestCase
{
    use SendingFixtures;
    use FeedbackFixtures;

    private const string OWNER = 'owner.person@example.net';

    private Tenant $tenant;

    /** @var array{connection: string, connection_id: int, domain: string, domain_id: int, from: string} */
    private array $setup;
    private string $secret;
    private int $sesIds = 0;

    /** @var array<string, true> messages whose feedback was sent */
    private array $answered = [];

    /** When false, SES's feedback never arrives. */
    private bool $feedback = true;

    protected function setUp(): void
    {
        parent::setUp();
        $this->tenant = $this->tenant('Live check tenant');
        $this->setup = $this->readyToSend($this->tenant, production: false);
        $this->useFakeSns();
        $this->services->useWebhookHttp(new FakeWebhookHttp());
        $this->secret = $this->key($this->tenant, name: 'Live check')['secret'];
    }

    public function testTheWholeCheckPassesAgainstTheRealApi(): void
    {
        $owner = $this->actorFor($this->member($this->tenant, 'owner', 'owner@example.com'));
        $this->services->webhookService()->create($owner, $this->tenant->publicId, ['url' => 'http://127.0.0.1:9/hook', 'event_types' => ['message.*']]);

        $report = $this->runCheck();

        $statuses = array_column($report->checks(), 'status', 'name');
        self::assertSame(array_fill_keys(array_keys($statuses), 'pass'), $statuses, $report->text());
        self::assertCount(15, $statuses);
        self::assertSame(0, $report->exitCode());
        self::assertStringContainsString(': sandbox (the SES sandbox: only verified recipients and the mailbox simulator)', $report->text());

        // Exactly four messages, one per allowed recipient, each handed to SES once.
        self::assertSame(4, (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE tenant_id = ?', [$this->tenant->id]));
        self::assertSame(4, (int) $this->db->value("SELECT COUNT(*) FROM delivery_attempts a JOIN messages m ON m.id = a.message_id WHERE m.tenant_id = ? AND a.state = 'accepted'", [$this->tenant->id]));
        self::assertSame(['delivered' => 2, 'hard_bounced' => 1, 'complained' => 1], array_map('intval', array_column($this->db->rows('SELECT state, COUNT(*) AS n FROM messages WHERE tenant_id = ? GROUP BY state ORDER BY state', [$this->tenant->id]), 'n', 'state')));
        // The two suppressions SES's feedback made are listed for clean-up, and nothing was deleted.
        self::assertSame(2, (int) $this->db->value("SELECT COUNT(*) FROM suppressions WHERE tenant_id = ? AND source = 'feedback' AND deleted_at IS NULL", [$this->tenant->id]));
        self::assertSame(2, substr_count($report->markdown(), 'curl -X DELETE'));
        self::assertSame(0, (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action LIKE '%.deleted' OR action LIKE '%.erased'"));
        self::assertStringNotContainsString($this->secret, $report->text() . $report->markdown());
        self::assertStringNotContainsString(self::OWNER, $report->text() . $report->markdown());
    }

    public function testWithoutFeedbackTheChecksThatNeedItFailAndTheRestStillRun(): void
    {
        $this->feedback = false;

        $report = $this->runCheck(['--wait=300']);

        $statuses = array_column($report->checks(), 'status', 'name');
        self::assertSame('pass', $statuses['Four messages sent']);
        self::assertSame('pass', $statuses['SES message ids in the ledger and the timeline'], 'SES took them: the ids are there');
        self::assertSame('fail', $statuses['Message 1, SES simulator: delivered']);
        self::assertSame('fail', $statuses['Suppression after the bounce']);
        self::assertSame('skipped', $statuses['Webhook deliveries']);
        self::assertSame(1, $report->exitCode());
        self::assertStringContainsString('Expected delivered; still accepted after 300 s.', $report->text());
    }

    public function testAnUnverifiedSenderIsRefusedAtTheFirstSendAndNothingElseGoesOut(): void
    {
        $report = $this->runCheck([], 'news@unverified.example');

        self::assertSame('fail', array_column($report->checks(), 'status', 'name')['Send 1 of 4']);
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE tenant_id = ?', [$this->tenant->id]));
        self::assertStringContainsString('The API did not take the message to success@simulator.amazonses.com (HTTP 422', $report->text());
        self::assertStringContainsString('POST /v1/tenants/' . $this->tenant->publicId . '/messages', $report->text());
    }

    /** @param list<string> $extra */
    private function runCheck(array $extra = [], ?string $from = null): Report
    {
        $options = Options::parse(array_merge(['--from=' . ($from ?? $this->setup['from']), '--to=' . self::OWNER, '--base-url=https://app.mailkern.test', '--interval=5'], $extra));
        self::assertNotNull($options);
        $masker = new Masker();
        $masker->addSecret($this->secret);

        return (new SesLiveCheck(
            new ApiClient($this->kernelHttp(), $options->baseUrl, new ApiKeySecret($this->secret)),
            $options,
            $this->waiter(),
            $masker,
            'lc-20261203-120000-0a1b2c',
            static function (string $line): void {
            },
        ))->run();
    }

    /** The API as Mailkern's own HTTP kernel answers it. */
    private function kernelHttp(): Http
    {
        $kernel = $this->services->httpKernel();

        return new class ($kernel) implements Http {
            public function __construct(private readonly \Mailkern\Http\HttpKernel $kernel)
            {
            }

            public function request(string $method, string $url, array $headers, ?string $body): HttpReply
            {
                $parts = parse_url($url);
                parse_str((string) ($parts['query'] ?? ''), $query);
                $h = [];
                foreach ($headers as $line) {
                    [$name, $value] = explode(':', $line, 2);
                    $h[strtolower(trim($name))] = trim($value);
                }
                $response = $this->kernel->handle(new Request($method, (string) $parts['path'], 'req-' . bin2hex(random_bytes(4)), $h, $query, $body ?? '', [], [], '203.0.113.9'));

                return new HttpReply($response->status, $response->body);
            }
        };
    }

    /** Waiting moves the frozen clock on, and meanwhile the worker sends and SES answers. */
    private function waiter(): Waiter
    {
        $test = $this;

        return new class ($test) implements Waiter {
            public function __construct(private readonly SesLiveCheckApiTest $test)
            {
            }

            public function now(): float
            {
                return $this->test->clockNow();
            }

            public function sleep(int $seconds): void
            {
                $this->test->world($seconds);
            }
        };
    }

    /** @internal for the waiter */
    public function clockNow(): float
    {
        return (float) $this->clock->now()->format('U.u');
    }

    /** @internal for the waiter: time passes, the worker hands queued messages to SES, SES's feedback arrives. */
    public function world(int $seconds): void
    {
        $this->clock->advance("PT{$seconds}S");
        $queued = (int) $this->db->value("SELECT COUNT(*) FROM messages WHERE tenant_id = ? AND state = 'queued'", [$this->tenant->id]);
        for ($i = 0; $i < $queued; $i++) {
            $this->aws->expect(SesApi::SES, 'SendEmail', ['MessageId' => RecordingSesClient::messageId(++$this->sesIds)]);
        }
        $this->runDelivery();
        if ($this->feedback) {
            foreach ($this->db->rows("SELECT public_id, provider_message_id FROM messages WHERE tenant_id = ? AND state = 'accepted'", [$this->tenant->id]) as $row) {
                $id = (string) $row['public_id'];
                if (isset($this->answered[$id])) {
                    continue;
                }
                $this->answered[$id] = true;
                $to = (string) $this->http('GET', "/v1/tenants/{$this->tenant->publicId}/messages/$id", $this->secret)->data()['to'];
                $events = match ($to) {
                    Recipients::BOUNCE => ['Bounce'],
                    Recipients::COMPLAINT => ['Delivery', 'Complaint'],
                    default => ['Delivery'],
                };
                foreach ($events as $event) {
                    $this->feedback($this->setup['connection_id'], FakeSns::sesEvent($event, (string) $row['provider_message_id'], $id, $to));
                }
            }
        }
        $this->services->outboxDispatcher()->dispatchBatch();
        $this->services->worker(['default'])->run(drain: true);
    }
}
