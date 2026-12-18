<?php

declare(strict_types=1);

namespace Mailkern\Tests\Fakes;

use Mailkern\LiveCheck\Http;
use Mailkern\LiveCheck\HttpFailed;
use Mailkern\LiveCheck\HttpReply;
use Mailkern\LiveCheck\Recipients;

/**
 * The Mailkern API as the live check sees it, answering with recorded shapes of the real responses (the fields
 * the OpenAPI description names; Integration\SesLiveCheckApiTest runs the same check against the real API).
 * Each message moves through the states scripted for its recipient, one state per poll. Every request is kept,
 * with its headers, so a test can see exactly what went out.
 */
final class FakeLiveCheckApi implements Http
{
    public const string TENANT = 'tnt_01M8XWD5G0TENANT00000000001';

    /** @var list<array{method: string, url: string, headers: list<string>, body: ?string}> */
    public array $requests = [];

    /** @var list<string> */
    public array $scopes = ['ses_connections:read', 'messages:write', 'messages:read', 'suppressions:read', 'usage:read', 'webhooks:read', 'audit:read'];

    /** @var list<array<string, mixed>> */
    public array $connections;

    /** @var list<array<string, mixed>> */
    public array $suppressions = [];

    /** @var array<string, list<string>> recipient (or 'owner') => the states it shows, one per poll */
    public array $progress = [
        Recipients::SUCCESS => ['queued', 'accepted', 'delivered'],
        Recipients::BOUNCE => ['queued', 'accepted', 'hard_bounced'],
        Recipients::COMPLAINT => ['queued', 'delivered', 'complained'],
        'owner' => ['accepted', 'delivered'],
    ];

    /** @var list<array<string, mixed>> */
    public array $webhooks = [];
    public bool $deliveries = true;
    public bool $audited = true;
    public bool $feedbackSuppresses = true;
    public ?int $dailyRemaining = null;
    public int $usageCounts = 4;

    /** Refuse this send (1 to 4) with a 422 problem. */
    public ?int $refuseSend = null;

    /** Fail the first attempt of this send (1 to 4) without an answer. */
    public ?int $dropSend = null;

    /** @var array<string, array{to: string, polls: int, submission: string, ses: string, state: string}> */
    private array $messages = [];
    private int $sends = 0;
    private bool $dropped = false;

    public function __construct()
    {
        $this->connections = [self::connection('sandbox')];
    }

    /** @return array<string, mixed> an SES connection as ses_connections.list returns it */
    public static function connection(string $state, bool $paused = false, ?int $max = 200, ?int $sentLast24h = 3, ?bool $sendingEnabled = true): array
    {
        return [
            'id' => 'conn_01M8XWD5G0CONNECTION0000001', 'object' => 'ses_connection', 'tenant_id' => self::TENANT, 'name' => 'SES eu-west-1',
            'region' => 'eu-west-1', 'state' => $state, 'state_reason' => "What $state means and what to do next.", 'paused' => $paused,
            'paused_reason' => null, 'access_key_id' => null, 'has_secret' => true, 'aws_account_id' => '444455556666',
            'sandbox' => $state === 'sandbox', 'sending_enabled' => $sendingEnabled,
            'quota' => ['max_24h_send' => $max, 'max_send_rate' => 1.0, 'sent_last_24h' => $sentLast24h],
        ];
    }

    /** @return list<array{method: string, url: string, headers: list<string>, body: ?string}> */
    public function posts(): array
    {
        return array_values(array_filter($this->requests, static fn (array $r): bool => $r['method'] === 'POST'));
    }

    public function request(string $method, string $url, array $headers, ?string $body): HttpReply
    {
        $this->requests[] = compact('method', 'url', 'headers', 'body');
        $parts = parse_url($url);
        $path = (string) ($parts['path'] ?? '');
        parse_str((string) ($parts['query'] ?? ''), $query);
        $t = preg_quote(self::TENANT, '#');

        if ($method === 'GET' && $path === '/v1/me') {
            return self::json(200, ['object' => 'me', 'actor_type' => 'api_key', 'is_operator' => false, 'scopes' => $this->scopes, 'user' => null,
                'tenant' => ['id' => self::TENANT, 'object' => 'tenant', 'name' => 'Example tenant'],
                'api_key' => ['id' => 'key_01M8XWD5G0APIKEY00000000001', 'object' => 'api_key', 'name' => 'Live check'], 'memberships' => [], 'view_as' => null]);
        }
        if ($method === 'GET' && preg_match("#^/v1/tenants/$t/ses-connections$#", $path) === 1) {
            return self::json(200, ['data' => $this->connections, 'next_cursor' => null]);
        }
        if ($method === 'GET' && $path === '/v1/usage') {
            $sent = count($this->messages);
            $done = $sent === 4 ? $this->usageCounts : 0;

            return self::json(200, ['object' => 'usage', 'tenant_id' => self::TENANT, 'from' => $query['from'] ?? '', 'to' => $query['to'] ?? '', 'retained_since' => '2026-11-05', 'partial' => false,
                'metrics' => ['messages_accepted', 'messages_delivered', 'messages_bounced', 'messages_complained', 'api_requests', 'smtp_messages'],
                'totals' => ['messages_accepted' => 10 + $done, 'messages_delivered' => 7 + ($done > 0 ? 3 : 0), 'messages_bounced' => $done > 0 ? 1 : 0, 'messages_complained' => $done > 0 ? 1 : 0, 'api_requests' => 50 + count($this->requests)],
                'today' => ['day' => '2026-12-05', 'messages_accepted' => 10, 'messages_in_flight' => 0, 'messages_counted' => 10, 'daily_messages_limit' => $this->dailyRemaining === null ? null : 10 + $this->dailyRemaining, 'remaining' => $this->dailyRemaining, 'held_by_limit' => 0],
                'data' => [], 'next_cursor' => null]);
        }
        if ($method === 'GET' && preg_match("#^/v1/tenants/$t/suppressions$#", $path) === 1) {
            $q = strtolower((string) ($query['q'] ?? ''));
            return self::json(200, ['data' => array_values(array_filter($this->suppressions, static fn (array $s): bool => $s['email'] === $q)), 'next_cursor' => null]);
        }
        if ($method === 'POST' && preg_match("#^/v1/tenants/$t/messages$#", $path) === 1) {
            return $this->send((string) $body);
        }
        if ($method === 'GET' && preg_match("#^/v1/tenants/$t/messages/(msg_\w+)(/timeline)?$#", $path, $m) === 1) {
            return isset($m[2]) ? $this->timeline($m[1]) : $this->poll($m[1]);
        }
        if ($method === 'GET' && preg_match("#^/v1/tenants/$t/webhooks$#", $path) === 1) {
            return self::json(200, ['data' => $this->webhooks, 'next_cursor' => null]);
        }
        if ($method === 'GET' && preg_match("#^/v1/tenants/$t/webhooks/(whk_\w+)/deliveries$#", $path, $m) === 1) {
            $id = (string) ($query['q'] ?? '');
            $data = $this->deliveries && isset($this->messages[$id]) ? [['id' => 'whd_01M8XWD5G0DELIVERY000000001', 'object' => 'webhook_delivery', 'endpoint_id' => $m[1], 'message_id' => $id, 'event_type' => 'message.delivered', 'state' => 'succeeded']] : [];

            return self::json(200, ['data' => $data, 'next_cursor' => null]);
        }
        if ($method === 'GET' && $path === '/v1/audit-events') {
            $sub = (string) ($query['q'] ?? '');
            $data = $this->audited ? [['id' => 'aud_01M8XWD5G0AUDIT00000000001', 'object' => 'audit_event', 'tenant_id' => self::TENANT, 'actor_type' => 'api_key', 'actor' => 'Live check (mk_ab12…)', 'action' => 'messages.submitted', 'target_type' => 'submission', 'target_id' => $sub, 'ip' => '203.0.113.9', 'detail' => [], 'created_at' => '2026-12-05T07:00:01Z']] : [];

            return self::json(200, ['data' => $data, 'next_cursor' => null]);
        }

        return self::json(404, ['type' => 'about:blank', 'title' => 'Not found', 'status' => 404, 'code' => 'not_found']);
    }

    private function send(string $body): HttpReply
    {
        $this->sends++;
        if ($this->dropSend === $this->sends && !$this->dropped) {
            $this->dropped = true;
            $this->sends--;
            throw new HttpFailed('No answer from the fake API: connection reset');
        }
        $input = json_decode($body, true, 512, JSON_THROW_ON_ERROR);
        if ($this->refuseSend === $this->sends) {
            return self::json(422, ['type' => 'https://mailkern.com/problems/validation', 'title' => 'The request is not valid', 'status' => 422, 'code' => 'validation',
                'errors' => [['pointer' => '/from', 'code' => 'domain_unverified', 'message' => 'The sending domain of ' . $input['from'] . ' is not verified.']]]);
        }
        $to = $input['to'][0];
        $n = count($this->messages) + 1;
        $id = sprintf('msg_01M8XWD5G0MESSAGE00000000%02d', $n);
        $sub = sprintf('sub_01M8XWD5G0SUBMISSION000000%02d', $n);
        $this->messages[$id] = ['to' => $to, 'polls' => 0, 'submission' => $sub, 'ses' => '', 'state' => 'queued', 'from' => $input['from'], 'subject' => $input['subject']];

        return self::json(201, ['id' => $sub, 'object' => 'submission', 'created' => true, 'messages' => [$this->message($id)]]);
    }

    private function poll(string $id): HttpReply
    {
        if (!isset($this->messages[$id])) {
            return self::json(404, ['type' => 'about:blank', 'title' => 'Not found', 'status' => 404, 'code' => 'not_found']);
        }
        $m = &$this->messages[$id];
        $states = $this->progress[$m['to']] ?? $this->progress['owner'];
        $m['polls']++;
        $m['state'] = $states[min($m['polls'], count($states) - 1)];
        if ($m['state'] !== 'queued' && $m['ses'] === '') {
            $m['ses'] = sprintf('0102018c-%04d-4a5b-9c8d-000000000000-000000', count(array_filter($this->messages, static fn (array $x): bool => $x['ses'] !== '')) + 1);
        }
        $reason = ['hard_bounced' => 'hard_bounced', 'complained' => 'complained'][$m['state']] ?? null;
        if ($reason !== null && $this->feedbackSuppresses && array_filter($this->suppressions, static fn (array $s): bool => $s['email'] === $m['to']) === []) {
            $this->suppressions[] = self::suppression($m['to'], $reason, 'feedback');
        }
        unset($m);

        return self::json(200, $this->message($id));
    }

    private function timeline(string $id): HttpReply
    {
        $m = $this->messages[$id];
        $data = [['kind' => 'event', 'type' => 'queued', 'at' => '2026-12-05T07:00:01Z', 'attempt' => null, 'error_category' => null, 'detail' => []]];
        if ($m['ses'] !== '') {
            $data[] = ['kind' => 'attempt', 'type' => 'attempt_accepted', 'at' => '2026-12-05T07:00:02Z', 'attempt' => 1, 'error_category' => null, 'detail' => ['provider_message_id' => $m['ses']]];
            $data[] = ['kind' => 'event', 'type' => 'accepted', 'at' => '2026-12-05T07:00:02Z', 'attempt' => null, 'error_category' => null, 'detail' => ['provider_message_id' => $m['ses']]];
        }

        return self::json(200, ['data' => $data]);
    }

    /** @return array<string, mixed> */
    private function message(string $id): array
    {
        $m = $this->messages[$id];

        return ['id' => $id, 'object' => 'message', 'tenant_id' => self::TENANT, 'submission_id' => $m['submission'], 'sending_domain_id' => 'dom_01M8XWD5G0DOMAIN000000000001',
            'from' => $m['from'], 'to' => $m['to'], 'subject' => $m['subject'], 'tags' => [], 'state' => $m['state'],
            'reason' => ['hard_bounced' => 'hard_bounce', 'complained' => 'complaint'][$m['state']] ?? null, 'last_error' => null,
            'attempts' => $m['ses'] === '' ? 0 : 1, 'provider_message_id' => $m['ses'] === '' ? null : $m['ses'], 'size_bytes' => 900,
            'scheduled_at' => null, 'accepted_at' => null, 'delivered_at' => null, 'version' => 1, 'created_at' => '2026-12-05T07:00:01Z',
            'created_by' => 'api_key:key_01M8XWD5G0APIKEY00000000001', 'updated_at' => '2026-12-05T07:00:01Z', 'deleted_at' => null, 'deleted_by' => null];
    }

    /** @return array<string, mixed> */
    public static function suppression(string $email, string $reason, string $source): array
    {
        return ['id' => 'sup_01M8XWD5G0' . strtoupper(substr(hash('sha256', $email), 0, 16)), 'object' => 'suppression', 'tenant_id' => self::TENANT, 'email' => $email,
            'reason' => $reason, 'source' => $source, 'note' => '', 'active' => true, 'version' => 1, 'created_at' => '2026-12-05T07:00:30Z',
            'created_by' => 'system', 'updated_at' => '2026-12-05T07:00:30Z', 'deleted_at' => null, 'deleted_by' => null];
    }

    /** @param array<string, mixed> $data */
    private static function json(int $status, array $data): HttpReply
    {
        return new HttpReply($status, json_encode($data, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES));
    }
}
