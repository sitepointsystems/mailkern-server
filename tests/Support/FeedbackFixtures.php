<?php

declare(strict_types=1);

namespace Mailkern\Tests\Support;

use Mailkern\Delivery\Providers\Ses\SesApi;
use Mailkern\Http\Response;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Fakes\FakeSns;
use Mailkern\Tests\Fakes\RecordingSesClient;

/**
 * Feedback on top of SendingFixtures: a fake SNS (FakeSns) that signs messages for real, messages actually
 * sent through the recorded SES, and the two ways a notification arrives: straight into the ingest service,
 * or as SNS posts it, over HTTP to /v1/feedback/ses/{token}.
 *
 * Use in an AppTestCase together with SendingFixtures.
 */
trait FeedbackFixtures
{
    protected FakeSns $sns;
    private int $sent = 0;

    protected function useFakeSns(): FakeSns
    {
        $this->sns = new FakeSns();
        $this->services->useSnsHttp($this->sns);
        return $this->sns;
    }

    protected function topicOf(int $connectionId): string
    {
        return (string) $this->db->value('SELECT sns_topic_arn FROM ses_connections WHERE id = ?', [$connectionId]);
    }

    protected function tokenOf(int $connectionId): string
    {
        return (string) $this->db->value('SELECT feedback_token FROM ses_connections WHERE id = ?', [$connectionId]);
    }

    /**
     * Sends one message through the pipeline and returns its public id and the id SES gave it.
     *
     * @return array{id: string, ses_id: string}
     */
    protected function sendOne(Actor $actor, Tenant $tenant, string $to, string $from = 'news@news-published.example'): array
    {
        $this->tick();
        $id = $this->sendAs($actor, $tenant, ['to' => [$to], 'from' => $from])['messages'][0]->publicId;
        $this->sent++;
        $sesId = RecordingSesClient::messageId(1000 + $this->sent);
        $this->aws->expect(SesApi::SES, 'SendEmail', ['MessageId' => $sesId]);
        $outcome = $this->services->dispatcher()->dispatch($this->messageId($id), 'test-worker');
        self::assertSame('accepted', $this->messageRow($id)['state'], 'the dispatcher answered ' . json_encode($outcome));
        return ['id' => $id, 'ses_id' => $sesId];
    }

    /**
     * A signed notification for the connection's topic, applied through the ingest service.
     *
     * @param array<string, mixed> $sesRecord
     * @return array{status: int, outcome: string}
     */
    protected function feedback(int $connectionId, array $sesRecord, ?string $snsMessageId = null): array
    {
        return $this->services->snsIngestService()->handle($this->tokenOf($connectionId), FakeSns::body($this->sns->notification($this->topicOf($connectionId), $sesRecord, $snsMessageId)));
    }

    /** As SNS posts it: text/plain, no key, no session. @param array<string, mixed>|string $message */
    protected function postFeedback(string $token, array|string $message): Response
    {
        return $this->http('POST', '/v1/feedback/ses/' . $token, null, is_string($message) ? $message : FakeSns::body($message), ['content-type' => 'text/plain; charset=UTF-8', 'x-amz-sns-message-type' => is_array($message) ? (string) ($message['Type'] ?? '') : '']);
    }

    protected function rawEventCount(): int
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM provider_raw_events');
    }
}
