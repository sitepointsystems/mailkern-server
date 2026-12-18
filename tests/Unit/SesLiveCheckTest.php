<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\LiveCheck\ApiClient;
use Mailkern\LiveCheck\ApiKeySecret;
use Mailkern\LiveCheck\Masker;
use Mailkern\LiveCheck\Options;
use Mailkern\LiveCheck\Recipients;
use Mailkern\LiveCheck\Report;
use Mailkern\LiveCheck\SesLiveCheck;
use Mailkern\Tests\Fakes\FakeLiveCheckApi;
use Mailkern\Tests\Fakes\FakeWaiter;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

/**
 * The live SES check (work item #21) against recorded fake API answers: no live call. What it sends, what it reads,
 * how it reads the connection's state and the messages' ends, and the report it writes, with the key never shown.
 */
final class SesLiveCheckTest extends TestCase
{
    private const string OWNER = 'owner.person@example.net';
    private const string FROM = 'checks@sender.example';

    private string $key;
    private FakeLiveCheckApi $api;
    private FakeWaiter $waiter;

    /** @var list<string> */
    private array $said = [];

    protected function setUp(): void
    {
        $this->key = 'mk_' . bin2hex(random_bytes(24));
        $this->api = new FakeLiveCheckApi();
        $this->waiter = new FakeWaiter();
        $this->said = [];
    }

    /** @param list<string> $extra */
    private function check(array $extra = []): Report
    {
        $options = Options::parse(array_merge(['--from=' . self::FROM, '--to=' . self::OWNER, '--base-url=https://app.mailkern.test'], $extra));
        self::assertNotNull($options);
        $masker = new Masker();
        $masker->addSecret($this->key);
        $check = new SesLiveCheck(
            new ApiClient($this->api, $options->baseUrl, new ApiKeySecret($this->key)),
            $options,
            $this->waiter,
            $masker,
            'lc-20261205-070000-abc123',
            function (string $line): void {
                $this->said[] = $line;
            },
        );

        return $check->run();
    }

    /** @return array<string, string> check name => status */
    private static function statuses(Report $report): array
    {
        return array_column($report->checks(), 'status', 'name');
    }

    private function everythingShown(Report $report): string
    {
        return implode("\n", $this->said) . "\n" . $report->text() . "\n" . $report->markdown();
    }

    public function testAFullRunPassesEveryCheckAndExitsZero(): void
    {
        $this->api->webhooks = [['id' => 'whk_01M8XWD5G0WEBHOOK000000001', 'object' => 'webhook_endpoint', 'state' => 'active', 'event_types' => ['message.*']]];

        $report = $this->check();

        self::assertSame([
            'API key' => 'pass',
            'SES connection' => 'pass',
            'Sending limits' => 'pass',
            'Earlier suppressions' => 'pass',
            'Four messages sent' => 'pass',
            'Message 1, SES simulator: delivered' => 'pass',
            'Message 2, SES simulator: hard bounce' => 'pass',
            'Message 3, SES simulator: complaint' => 'pass',
            "Message 4, the owner's own inbox" => 'pass',
            'SES message ids in the ledger and the timeline' => 'pass',
            'Suppression after the bounce' => 'pass',
            'Suppression after the complaint' => 'pass',
            'Webhook deliveries' => 'pass',
            'Audit trail' => 'pass',
            'Usage counts' => 'pass',
        ], self::statuses($report));
        self::assertSame(0, $report->exitCode());
        self::assertContains('check your inbox for run lc-20261205-070000-abc123', $this->said);
        self::assertStringContainsString('Check your inbox for run lc-20261205-070000-abc123', $report->text());
        self::assertStringContainsString('Since the run started: accepted +4, delivered +3, bounced +1, complained +1', $report->text());
        self::assertStringContainsString('Result: 15 passed, 0 failed, 0 skipped. Exit code 0.', $report->text());
    }

    public function testItSendsExactlyFourMessagesOnePerAllowedRecipientWithTheRunIdInSubjectAndBody(): void
    {
        $this->check();

        $posts = $this->api->posts();
        self::assertCount(Recipients::MAX_MESSAGES, $posts);
        $sentTo = [];
        foreach ($posts as $i => $post) {
            $body = json_decode((string) $post['body'], true, 512, JSON_THROW_ON_ERROR);
            self::assertSame(self::FROM, $body['from']);
            self::assertCount(1, $body['to'], 'one recipient per request');
            $sentTo[] = $body['to'][0];
            self::assertSame(sprintf('Mailkern live check lc-20261205-070000-abc123 (%d of 4)', $i + 1), $body['subject']);
            self::assertStringContainsString('This is a Mailkern live check, run lc-20261205-070000-abc123', $body['text']);
            self::assertSame(['live_check' => 'lc-20261205-070000-abc123'], $body['tags']);
            self::assertContains('Idempotency-Key: ses-live-check-lc-20261205-070000-abc123-' . ($i + 1), $post['headers']);
        }
        self::assertSame([Recipients::SUCCESS, Recipients::BOUNCE, Recipients::COMPLAINT, self::OWNER], $sentTo);
    }

    public function testTheKeyTravelsOnlyInTheAuthorizationHeaderAndNothingIsDeleted(): void
    {
        $this->check();

        self::assertNotEmpty($this->api->requests);
        foreach ($this->api->requests as $r) {
            self::assertContains($r['method'], ['GET', 'POST'], 'the check never deletes, edits or releases anything');
            self::assertStringStartsWith('https://app.mailkern.test/v1/', $r['url']);
            self::assertStringNotContainsString($this->key, $r['url']);
            self::assertStringNotContainsString($this->key, (string) $r['body']);
            self::assertContains('Authorization: Bearer ' . $this->key, $r['headers']);
            $others = array_filter($r['headers'], fn (string $h): bool => str_contains($h, $this->key) && !str_starts_with($h, 'Authorization: '));
            self::assertSame([], $others);
        }
    }

    public function testTheKeyAndTheOwnersAndSendersAddressesNeverAppearInAnyOutput(): void
    {
        $this->api->progress[Recipients::BOUNCE] = ['queued', 'accepted'];
        $report = $this->check(['--wait=60']);

        $shown = $this->everythingShown($report);
        self::assertSame(1, $report->exitCode());
        self::assertStringNotContainsString($this->key, $shown);
        self::assertStringNotContainsString(substr($this->key, 3, 16), $shown);
        self::assertStringNotContainsString(self::OWNER, $shown);
        self::assertStringNotContainsString(self::FROM, $shown);
        self::assertStringContainsString('o***@example.net', $shown);
        self::assertStringContainsString('c***@sender.example', $shown);
        self::assertStringContainsString(Recipients::BOUNCE, $shown, 'the simulator addresses stay readable');
    }

    /** @return iterable<string, array{0: array<string, mixed>}> */
    public static function connectionsThatCannotSend(): iterable
    {
        foreach (['pending_credentials', 'credentials_invalid', 'feedback_pending', 'degraded', 'paused'] as $state) {
            yield $state => [FakeLiveCheckApi::connection($state)];
        }
        yield 'sandbox but paused' => [FakeLiveCheckApi::connection('sandbox', paused: true)];
        yield 'ready but AWS switched sending off' => [FakeLiveCheckApi::connection('ready', sendingEnabled: false)];
    }

    /** @param array<string, mixed> $connection */
    #[DataProvider('connectionsThatCannotSend')]
    public function testAConnectionThatCannotSendStopsTheRunBeforeAnythingIsSent(array $connection): void
    {
        $this->api->connections = [$connection];

        $report = $this->check();

        self::assertSame([], $this->api->posts());
        self::assertSame(['API key' => 'pass', 'SES connection' => 'fail'], self::statuses($report));
        self::assertSame(1, $report->exitCode());
        self::assertStringContainsString('No connection can send, so nothing was sent.', $report->text());
        self::assertStringContainsString((string) $connection['state_reason'], $report->text(), 'the connection\'s own reason is shown');
        self::assertStringContainsString('GET /v1/tenants/' . FakeLiveCheckApi::TENANT . '/ses-connections', $report->text(), 'with the exact answer');
    }

    public function testATenantWithoutAConnectionStopsTheRun(): void
    {
        $this->api->connections = [];

        $report = $this->check();

        self::assertSame([], $this->api->posts());
        self::assertStringContainsString('The tenant has no SES connection.', $report->text());
    }

    public function testSandboxAndReadyConnectionsCanSendAndTheStateIsSaidPlainly(): void
    {
        $this->api->connections = [FakeLiveCheckApi::connection('ready', max: 50000, sentLast24h: 120)];
        $ready = $this->check();
        self::assertSame('pass', self::statuses($ready)['SES connection']);
        self::assertStringContainsString('SES eu-west-1 (conn_01M8XWD5G0CONNECTION0000001, eu-west-1): ready, 49880 of 50000 sends left in 24 hours', $ready->text());

        $this->setUp();
        $sandbox = $this->check();
        self::assertStringContainsString(': sandbox (the SES sandbox: only verified recipients and the mailbox simulator), 197 of 200 sends left in 24 hours', $sandbox->text());
        self::assertSame(0, $sandbox->exitCode());
    }

    public function testTooFewSendsLeftInTheQuotaOrUnderTheDailyLimitStopTheRun(): void
    {
        $this->api->connections = [FakeLiveCheckApi::connection('sandbox', max: 200, sentLast24h: 197)];
        $quota = $this->check();
        self::assertSame([], $this->api->posts());
        self::assertStringContainsString("Only 3 sends are left in SES's 24-hour quota; the check needs 4. Nothing was sent.", $quota->text());

        $this->setUp();
        $this->api->dailyRemaining = 2;
        $limit = $this->check();
        self::assertSame([], $this->api->posts());
        self::assertStringContainsString("The tenant's daily message limit leaves 2 messages today; the check needs 4. Nothing was sent.", $limit->text());
    }

    public function testAKeyWithoutTheNeededScopesStopsTheRun(): void
    {
        $this->api->scopes = ['messages:read', 'usage:read'];

        $report = $this->check();

        self::assertSame(['API key' => 'fail'], self::statuses($report));
        self::assertStringContainsString('The key lacks the scopes ses_connections:read, messages:write, suppressions:read.', $report->text());
        self::assertCount(1, $this->api->requests);
    }

    public function testAnAddressSuppressedBeforeTheRunStopsItWithTheStepsToReleaseIt(): void
    {
        $this->api->suppressions = [FakeLiveCheckApi::suppression(Recipients::BOUNCE, 'hard_bounced', 'feedback')];

        $report = $this->check();

        self::assertSame([], $this->api->posts());
        self::assertSame('fail', self::statuses($report)['Earlier suppressions']);
        $text = $report->text();
        self::assertStringContainsString('Already suppressed in this tenant, so their messages would not be sent: bounce@simulator.amazonses.com (hard_bounced, sup_', $text);
        self::assertStringContainsString("in the app, the tenant's Suppressions tab, the row's ⋮ menu, Delete", $text);
        self::assertMatchesRegularExpression('#curl -X DELETE -H "Authorization: Bearer \$\(cat ~/.config/mailkern/api-key\)" https://app.mailkern.test/v1/tenants/tnt_\w+/suppressions/sup_\w+#', $text);
    }

    public function testTheReportListsTheSuppressionsTheRunCausedAndHowToReleaseThem(): void
    {
        $report = $this->check();

        $markdown = $report->markdown();
        self::assertStringContainsString("## Clean-up\n\nThis check deletes nothing.", $markdown);
        self::assertSame(1, substr_count($markdown, '- bounce@simulator.amazonses.com is suppressed (hard_bounced, sup_'));
        self::assertSame(1, substr_count($markdown, '- complaint@simulator.amazonses.com is suppressed (complained, sup_'));
        self::assertSame(2, substr_count($markdown, 'curl -X DELETE'));
    }

    public function testABounceThatNeverComesFailsAfterTheWaitWithTheExactAnswer(): void
    {
        $this->api->progress[Recipients::BOUNCE] = ['queued', 'accepted', 'delivered'];

        $report = $this->check(['--wait=120', '--interval=10']);

        $statuses = self::statuses($report);
        self::assertSame('fail', $statuses['Message 2, SES simulator: hard bounce']);
        self::assertSame('pass', $statuses['Message 1, SES simulator: delivered']);
        self::assertSame('fail', $statuses['Suppression after the bounce']);
        self::assertSame(1, $report->exitCode());
        $text = $report->text();
        self::assertStringContainsString('Expected hard_bounced; still delivered after 120 s.', $text);
        self::assertStringContainsString("--- Message 2, SES simulator: hard bounce\nGET /v1/tenants/" . FakeLiveCheckApi::TENANT . '/messages/msg_', $text);
        self::assertStringContainsString('"state":"delivered"', $text);
        self::assertStringContainsString('"from":"c***@sender.example"', $text, 'the exact answer, with the sender masked');
    }

    public function testPollingStopsAtTheWaitLimit(): void
    {
        foreach ([Recipients::SUCCESS, Recipients::BOUNCE, Recipients::COMPLAINT, 'owner'] as $who) {
            $this->api->progress[$who] = ['queued'];
        }

        $start = $this->waiter->now();
        $report = $this->check(['--wait=60', '--interval=5']);

        self::assertSame(1, $report->exitCode());
        // 60 s of polling, then the suppressions, webhooks, audit and usage each get at most the settle time.
        self::assertLessThanOrEqual(60 + 5 + 4 * (SesLiveCheck::SETTLE_SECONDS + 5), (int) ($this->waiter->now() - $start));
        $polls = array_filter($this->api->requests, static fn (array $r): bool => preg_match('#/messages/msg_\w+$#', $r['url']) === 1);
        self::assertSame(4 * 12, count($polls), 'every 5 s for 60 s, four messages');
        self::assertStringContainsString('Expected delivered; still queued after 60 s.', $report->text());
    }

    public function testARefusedSendStopsTheRemainingSendsAndShowsTheProblem(): void
    {
        $this->api->refuseSend = 2;

        $report = $this->check();

        self::assertCount(2, $this->api->posts());
        self::assertSame('fail', self::statuses($report)['Send 2 of 4']);
        $text = $report->text();
        self::assertStringContainsString('The API did not take the message to bounce@simulator.amazonses.com (HTTP 422, validation). The remaining messages were not sent.', $text);
        self::assertStringContainsString('"message":"The sending domain of c***@sender.example is not verified."', $text);
        self::assertArrayNotHasKey('Four messages sent', self::statuses($report));
        self::assertSame(1, $report->exitCode());
    }

    public function testASendWithoutAnAnswerIsTriedOnceMoreWithTheSameIdempotencyKey(): void
    {
        $this->api->dropSend = 1;

        $report = $this->check();

        $posts = $this->api->posts();
        self::assertCount(5, $posts, 'one retry');
        $keys = array_map(static fn (array $p): string => (string) current(array_filter($p['headers'], static fn (string $h): bool => str_starts_with($h, 'Idempotency-Key:'))), $posts);
        self::assertSame($keys[0], $keys[1], 'the retry carries the same Idempotency-Key, so the message cannot go out twice');
        self::assertCount(4, array_unique($keys));
        self::assertSame(0, $report->exitCode());
    }

    public function testWithoutAWebhookEndpointTheWebhookCheckIsSkippedWithTheReason(): void
    {
        $report = $this->check();

        self::assertSame('skipped', self::statuses($report)['Webhook deliveries']);
        self::assertStringContainsString('SKIP    Webhook deliveries: The tenant has no active webhook endpoint for message events.', $report->text());
        self::assertSame(0, $report->exitCode(), 'a skipped check does not fail the run');
    }

    public function testAnEndpointForEveryMessageEventWithoutDeliveriesFails(): void
    {
        $this->api->webhooks = [['id' => 'whk_01M8XWD5G0WEBHOOK000000001', 'object' => 'webhook_endpoint', 'state' => 'active', 'event_types' => ['*']]];
        $this->api->deliveries = false;

        $report = $this->check();

        self::assertSame('fail', self::statuses($report)['Webhook deliveries']);
        self::assertStringContainsString('0 deliveries for the run\'s messages across 1 endpoint(s); 0 of 4 messages have one.', $report->text());
    }

    public function testWithoutTheOptionalScopesWebhooksAndAuditAreSkipped(): void
    {
        $this->api->scopes = SesLiveCheck::REQUIRED_SCOPES;

        $report = $this->check();

        $statuses = self::statuses($report);
        self::assertSame(['skipped', 'skipped'], [$statuses['Webhook deliveries'], $statuses['Audit trail']]);
        self::assertStringContainsString('The key lacks the scope webhooks:read.', $report->text());
        self::assertStringContainsString('The key lacks the scope audit:read.', $report->text());
        self::assertSame(0, $report->exitCode());
    }

    public function testFeedbackWithoutASuppressionFails(): void
    {
        $this->api->feedbackSuppresses = false;

        $report = $this->check();

        self::assertSame('fail', self::statuses($report)['Suppression after the complaint']);
        self::assertStringContainsString('No active suppression of complaint@simulator.amazonses.com in the tenant.', $report->text());
    }

    public function testASuppressionWithTheWrongSourceFails(): void
    {
        $this->api->feedbackSuppresses = false;
        $this->api->progress[Recipients::BOUNCE] = ['queued', 'accepted', 'hard_bounced'];
        // Somebody suppressed the address by hand during the run.
        $this->waiter = new FakeWaiter(onSleep: function (): void {
            if ($this->api->suppressions === [] && count($this->api->posts()) === 4) {
                $this->api->suppressions[] = FakeLiveCheckApi::suppression(Recipients::BOUNCE, 'manual', 'manual');
            }
        });

        $report = $this->check();

        self::assertStringContainsString('bounce@simulator.amazonses.com is suppressed with reason manual and source manual; expected hard_bounced and feedback.', $report->text());
    }

    public function testUsageThatDidNotMoveFails(): void
    {
        $this->api->usageCounts = 0;

        $report = $this->check();

        self::assertSame('fail', self::statuses($report)['Usage counts']);
        self::assertStringContainsString('messages_accepted moved by 0 since the run started; expected at least 4.', $report->text());
    }

    public function testTheReportHasOneLinePerCheckAndATableInMarkdown(): void
    {
        $report = $this->check();

        $text = $report->text();
        self::assertStringStartsWith("Mailkern live SES check, run lc-20261205-070000-abc123\n\nBase URL  https://app.mailkern.test\nTenant    " . FakeLiveCheckApi::TENANT . "\nFrom      c***@sender.example\nTo        o***@example.net and the three SES simulator addresses\n", $text);
        self::assertMatchesRegularExpression('/^PASS    API key: Tenant tnt_\w+, key "Live check", with the scopes the check needs\.$/m', $text);
        self::assertMatchesRegularExpression('/^  2 SES simulator: hard bounce: bounce@simulator\.amazonses\.com, msg_\w+, SES 0102018c-\S+, hard_bounced after \d+ s$/m', $text);

        $markdown = $report->markdown();
        self::assertStringStartsWith("# Mailkern live SES check, run `lc-20261205-070000-abc123`\n", $markdown);
        self::assertStringContainsString("## Checks\n\n| Result | Check | Detail |\n|---|---|---|\n| pass | API key | Tenant ", $markdown);
        self::assertStringContainsString("| # | Recipient | Message | SES message id | State | Time to end |\n|---|---|---|---|---|---|\n| 1 | success@simulator.amazonses.com (SES simulator: delivered) | `msg_", $markdown);
        self::assertStringContainsString('| 4 | o***@example.net (the owner\'s own inbox) | `msg_', $markdown);
        self::assertStringEndsWith("Result: 14 passed, 0 failed, 1 skipped. Exit code 0.\n", $markdown);
    }
}
