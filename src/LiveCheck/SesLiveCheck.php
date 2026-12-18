<?php

declare(strict_types=1);

namespace Mailkern\LiveCheck;

/**
 * The controlled live test against Amazon SES (docs/PLAN.md, decision 3; work item #21), through the public API
 * only, for the tenant the API key belongs to:
 *
 * 1. who the key is, and that it holds the scopes the check reads and sends with;
 * 2. the SES connection's state: sandbox or ready can send, anything else stops with the connection's reason;
 * 3. the tenant's limits (SES's 24-hour quota, the daily message limit) leave room for four messages, and none of
 *    the four recipients is suppressed already;
 * 4. four messages, one per recipient: SES's success, bounce and complaint simulator addresses and the owner's own
 *    verified address (SendGuard enforces the allowlist and the count);
 * 5. polling until each message ends, up to --wait;
 * 6. the checks: each message's final state, its SES message id in the ledger and the timeline, the suppressions
 *    feedback made for the bounce and the complaint, webhook deliveries (when the tenant has an endpoint), the
 *    audit trail, and the usage counts.
 *
 * It deletes nothing; the report lists the suppressions it caused and how to release them.
 */
final class SesLiveCheck
{
    public const array REQUIRED_SCOPES = ['ses_connections:read', 'messages:write', 'messages:read', 'suppressions:read', 'usage:read'];

    /** States a message does not leave on its own: SES refused it, Mailkern gave up, or it was never sent. */
    private const array STOPPED = ['suppressed', 'rejected', 'failed', 'cancelled'];

    /** How long webhook deliveries, suppressions and usage get to catch up once the messages have ended. */
    public const int SETTLE_SECONDS = 60;

    private Report $report;
    private SendGuard $guard;
    private string $tenant = '';

    /** @var list<string> */
    private array $scopes = [];

    /**
     * @var array<int, array{role: string, to: string, expect: string, label: string, id: string, submission: string, state: string, ses: string, sent_at: float, ended_at: ?float, last: ApiReply}>
     */
    private array $sent = [];

    /** @var list<array<string, mixed>> */
    private array $caused = [];

    /** @var \Closure(string): void */
    private \Closure $say;

    /** @param callable(string): void $say progress lines, already masked */
    public function __construct(
        private readonly ApiClient $api,
        private readonly Options $options,
        private readonly Waiter $waiter,
        private readonly Masker $masker,
        private readonly string $runId,
        callable $say,
    ) {
        $this->say = \Closure::fromCallable($say);
        $this->guard = new SendGuard($options->recipients);
        $this->report = new Report($masker, $runId, $options->baseUrl, $options->from, $options->recipients->owner, $waiter->now());
    }

    public static function newRunId(float $now): string
    {
        return 'lc-' . gmdate('Ymd-His', (int) $now) . '-' . bin2hex(random_bytes(3));
    }

    /**
     * What one send posts. The subject and body say it is a Mailkern live check and carry the run id.
     *
     * @return array{from: string, to: list<string>, subject: string, text: string, tags: array{live_check: string}}
     */
    public static function payload(string $from, string $to, string $runId, int $slot, string $label): array
    {
        return [
            'from' => $from,
            'to' => [$to],
            'subject' => sprintf('Mailkern live check %s (%d of %d)', $runId, $slot, Recipients::MAX_MESSAGES),
            'text' => "This is a Mailkern live check, run $runId, message $slot of " . Recipients::MAX_MESSAGES . " ($label).\n\n"
                . "bin/ses-live-check sent it through this tenant's own Amazon SES connection, to prove that sending, bounces and complaints work end to end.\n"
                . "No reply is needed. The run sends no other mail.\n",
            'tags' => ['live_check' => $runId],
        ];
    }

    public function run(): Report
    {
        try {
            $this->steps();
        } catch (HttpFailed $e) {
            $this->report->fail('Connection to the API', $e->getMessage() . '. The run stopped here.');
        }
        $this->report->finish($this->waiter->now());

        return $this->report;
    }

    private function steps(): void
    {
        $this->say(sprintf('Mailkern live SES check, run %s, against %s', $this->runId, $this->options->baseUrl));
        if (!$this->whoAmI() || !$this->connection()) {
            return;
        }
        $day = gmdate('Y-m-d', (int) $this->waiter->now());
        $before = $this->usageBefore($day);
        if ($before === null || !$this->noEarlierSuppressions()) {
            return;
        }
        $this->send();
        if ($this->sent === []) {
            return;
        }
        $this->await();
        $this->checkStates();
        $this->checkSesIds();
        $this->checkSuppressions();
        $this->checkWebhooks();
        $this->checkAudit();
        $this->checkUsage($day, $before);
        $this->report->note('The four messages stay in the tenant\'s ledger, tagged live_check=' . $this->runId . ', until its retention removes them.');
    }

    private function whoAmI(): bool
    {
        $r = $this->api->get('/v1/me');
        if (!$r->ok()) {
            $this->report->fail('API key', sprintf('The API refused the key (HTTP %d%s).', $r->status, $r->code() === null ? '' : ', ' . $r->code()), $r);

            return false;
        }
        $tenant = $r->json['tenant']['id'] ?? null;
        if (($r->json['actor_type'] ?? null) !== 'api_key' || !is_string($tenant) || $tenant === '') {
            $this->report->fail('API key', 'The key does not belong to a tenant: use an API key made in the tenant whose SES connection is to be tested.', $r);

            return false;
        }
        $this->tenant = $tenant;
        $this->report->tenant($tenant);
        $scopes = $r->json['scopes'] ?? [];
        $this->scopes = is_array($scopes) ? array_values(array_filter($scopes, 'is_string')) : [];
        $missing = array_values(array_diff(self::REQUIRED_SCOPES, $this->scopes));
        if ($missing !== []) {
            $this->report->fail('API key', 'The key lacks the scopes ' . implode(', ', $missing) . '. Give it those (tab API keys) or use another key.');

            return false;
        }
        $name = $r->json['api_key']['name'] ?? '';
        $this->report->pass('API key', sprintf('Tenant %s, key "%s", with the scopes the check needs.', $tenant, is_string($name) ? $name : ''));

        return true;
    }

    private function connection(): bool
    {
        $r = $this->api->get("/v1/tenants/$this->tenant/ses-connections");
        if (!$r->ok()) {
            $this->report->fail('SES connection', 'The connections could not be read.', $r);

            return false;
        }
        $verdict = ConnectionVerdict::of($r->data());
        foreach ($verdict->lines as $line) {
            $this->say('SES connection ' . $line);
        }
        if (!$verdict->canSend) {
            $this->report->fail('SES connection', 'No connection can send, so nothing was sent. ' . implode('; ', $verdict->lines), null, $r->evidence());

            return false;
        }
        $this->report->pass('SES connection', implode('; ', $verdict->lines));
        if ($verdict->remaining24h !== null && $verdict->remaining24h < Recipients::MAX_MESSAGES) {
            $this->report->fail('Sending limits', sprintf('Only %d sends are left in SES\'s 24-hour quota; the check needs %d. Nothing was sent.', $verdict->remaining24h, Recipients::MAX_MESSAGES));

            return false;
        }

        return true;
    }

    /** @return array<string, int>|null the day's totals before sending, or null when the check must stop */
    private function usageBefore(string $day): ?array
    {
        $r = $this->api->get('/v1/usage', ['from' => $day, 'to' => $day]);
        if (!$r->ok()) {
            $this->report->fail('Sending limits', 'The usage report could not be read.', $r);

            return null;
        }
        $today = $r->json['today'] ?? null;
        $remaining = is_array($today) ? ($today['remaining'] ?? null) : null;
        if (is_int($remaining) && $remaining < Recipients::MAX_MESSAGES) {
            $this->report->fail('Sending limits', sprintf('The tenant\'s daily message limit leaves %d messages today; the check needs %d. Nothing was sent.', $remaining, Recipients::MAX_MESSAGES));

            return null;
        }
        $this->report->pass('Sending limits', is_int($remaining) ? sprintf('%d messages left under the tenant\'s daily limit today.', $remaining) : 'The tenant has no daily message limit.');

        return self::totals($r);
    }

    private function noEarlierSuppressions(): bool
    {
        $found = [];
        foreach ($this->options->recipients->plan() as $p) {
            [$row, $r] = $this->activeSuppression($p['to']);
            if (!$r->ok()) {
                $this->report->fail('Earlier suppressions', 'The suppression list could not be read.', $r);

                return false;
            }
            if ($row !== null) {
                $found[] = $row;
            }
        }
        if ($found !== []) {
            $names = array_map(static fn (array $row): string => sprintf('%s (%s, %s)', (string) $row['email'], (string) $row['reason'], (string) $row['id']), $found);
            $this->report->fail('Earlier suppressions', 'Already suppressed in this tenant, so their messages would not be sent: ' . implode(', ', $names) . '. Release them (see Clean-up) and run again. Nothing was sent.');
            foreach ($found as $row) {
                $this->cleanupLine($row);
            }

            return false;
        }
        $this->report->pass('Earlier suppressions', 'None of the four recipients is suppressed in the tenant.');

        return true;
    }

    private function send(): void
    {
        foreach ($this->options->recipients->plan() as $i => $p) {
            $slot = $i + 1;
            $this->guard->admit($slot, [$p['to']]);
            $path = "/v1/tenants/$this->tenant/messages";
            $payload = self::payload($this->options->from, $p['to'], $this->runId, $slot, $p['label']);
            $idempotency = "ses-live-check-$this->runId-$slot";
            try {
                $r = $this->api->post($path, $payload, $idempotency);
            } catch (HttpFailed $e) {
                $this->say("Send $slot got no answer; trying once more with the same Idempotency-Key, so it cannot go out twice.");
                try {
                    $r = $this->api->post($path, $payload, $idempotency);
                } catch (HttpFailed $again) {
                    $this->report->fail("Send $slot of 4", 'No answer from the API, twice: ' . $again->getMessage() . '. The remaining messages were not sent.');

                    return;
                }
            }
            $message = $r->json['messages'][0] ?? null;
            if (!in_array($r->status, [200, 201], true) || !is_array($message) || !is_string($message['id'] ?? null)) {
                $this->report->fail("Send $slot of 4", sprintf('The API did not take the message to %s (HTTP %d%s). The remaining messages were not sent.', $p['to'], $r->status, $r->code() === null ? '' : ', ' . $r->code()), $r);

                return;
            }
            $now = $this->waiter->now();
            $this->sent[$slot] = $p + [
                'id' => $message['id'],
                'submission' => is_string($r->json['id'] ?? null) ? $r->json['id'] : '',
                'state' => is_string($message['state'] ?? null) ? $message['state'] : 'unknown',
                'ses' => is_string($message['provider_message_id'] ?? null) ? $message['provider_message_id'] : '',
                'sent_at' => $now,
                'ended_at' => null,
                'last' => $r,
            ];
            $this->say(sprintf('Sent %d of 4 to %s as %s (%s).', $slot, $p['to'], $message['id'], $this->sent[$slot]['state']));
        }
        $this->report->pass('Four messages sent', sprintf('One per recipient, run %s: %s.', $this->runId, implode(', ', array_map(static fn (array $s): string => $s['id'], $this->sent))));
    }

    private function await(): void
    {
        $first = min(array_column($this->sent, 'sent_at'));
        $deadline = $first + $this->options->wait;
        $this->say(sprintf('Waiting for the messages to end: every %d s, at most %d s.', $this->options->interval, $this->options->wait));
        while (true) {
            $pending = [];
            foreach ($this->sent as $slot => $s) {
                if ($this->ended($s)) {
                    $this->sent[$slot]['ended_at'] ??= $this->waiter->now();
                } else {
                    $pending[] = $slot;
                }
            }
            if ($pending === [] || $this->waiter->now() >= $deadline) {
                return;
            }
            $this->waiter->sleep($this->options->interval);
            foreach ($pending as $slot) {
                $s = $this->sent[$slot];
                try {
                    $r = $this->api->get("/v1/tenants/$this->tenant/messages/{$s['id']}");
                } catch (HttpFailed $e) {
                    $this->say('No answer while polling ' . $s['id'] . '; trying again.');
                    continue;
                }
                if (!$r->ok()) {
                    $this->sent[$slot]['last'] = $r;
                    continue;
                }
                $state = is_string($r->json['state'] ?? null) ? $r->json['state'] : 'unknown';
                $this->sent[$slot]['last'] = $r;
                $this->sent[$slot]['ses'] = is_string($r->json['provider_message_id'] ?? null) ? $r->json['provider_message_id'] : $s['ses'];
                if ($state !== $s['state']) {
                    $this->say(sprintf('%s (%s): %s after %d s.', $s['id'], $s['to'], $state, (int) round($this->waiter->now() - $s['sent_at'])));
                }
                $this->sent[$slot]['state'] = $state;
            }
        }
    }

    /** @param array{expect: string, state: string} $s */
    private function ended(array $s): bool
    {
        $state = $s['state'];
        if ($state === $s['expect'] || in_array($state, self::STOPPED, true)) {
            return true;
        }

        // A delivered report can still be followed by the complaint or bounce the simulator promises; a bounce or
        // complaint is as far as a message goes.
        return in_array($state, ['hard_bounced', 'complained'], true);
    }

    private function checkStates(): void
    {
        foreach ($this->sent as $slot => $s) {
            $seconds = $s['ended_at'] === null ? null : (int) round($s['ended_at'] - $s['sent_at']);
            $this->report->message($slot, $s['label'], $s['to'], $s['id'], $s['ses'], $s['state'], $seconds);
            $name = "Message $slot, {$s['label']}";
            if ($s['state'] === $s['expect']) {
                $this->report->pass($name, sprintf('%s after %d s.', $s['state'], (int) $seconds));
                if ($s['role'] === 'owner') {
                    $line = "Check your inbox for run $this->runId: Mailkern reports the message to {$s['to']} delivered; only you can see that it arrived (subject \"Mailkern live check $this->runId (4 of 4)\").";
                    $this->report->note($line);
                    $this->say("check your inbox for run $this->runId");
                }
                continue;
            }
            $json = $s['last']->json ?? [];
            $why = trim(implode(' ', array_filter([
                is_string($json['reason'] ?? null) ? 'Reason: ' . $json['reason'] . '.' : '',
                is_string($json['last_error'] ?? null) ? $json['last_error'] : '',
            ])));
            $detail = $s['ended_at'] === null
                ? sprintf('Expected %s; still %s after %d s.', $s['expect'], $s['state'], $this->options->wait)
                : sprintf('Expected %s; ended as %s after %d s.', $s['expect'], $s['state'], (int) $seconds);
            $this->report->fail($name, trim("$detail $why"), $s['last']);
        }
    }

    private function checkSesIds(): void
    {
        $problems = [];
        $evidence = null;
        foreach ($this->sent as $slot => $s) {
            if ($s['ses'] === '') {
                $problems[] = "message $slot ({$s['id']}, {$s['state']}) has no SES message id";
                $evidence ??= $s['last']->evidence();
                continue;
            }
            $r = $this->api->get("/v1/tenants/$this->tenant/messages/{$s['id']}/timeline");
            if (!$r->ok()) {
                $problems[] = "message $slot: the timeline could not be read";
                $evidence ??= $r->evidence();
                continue;
            }
            if (!str_contains((string) json_encode($r->json, JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE), $s['ses'])) {
                $problems[] = "message $slot: the timeline does not show {$s['ses']}";
                $evidence ??= $r->evidence();
            }
        }
        $name = 'SES message ids in the ledger and the timeline';
        if ($problems === []) {
            $this->report->pass($name, 'Each message holds its SES message id (provider_message_id), and its timeline shows it.');
        } else {
            $this->report->fail($name, ucfirst(implode('; ', $problems)) . '.', null, $evidence);
        }
    }

    private function checkSuppressions(): void
    {
        foreach ([['bounce', Recipients::BOUNCE, 'hard_bounced'], ['complaint', Recipients::COMPLAINT, 'complained']] as [$role, $address, $reason]) {
            $name = "Suppression after the $role";
            if (!in_array($address, array_column($this->sent, 'to'), true)) {
                $this->report->skip($name, 'The message was not sent.');
                continue;
            }
            $row = null;
            $reply = null;
            $this->eventually(function () use ($address, &$row, &$reply): bool {
                [$row, $reply] = $this->activeSuppression($address);

                return $row !== null;
            });
            if ($row === null) {
                $this->report->fail($name, "No active suppression of $address in the tenant.", $reply);
                continue;
            }
            $this->caused[] = $row;
            $this->cleanupLine($row);
            if ($row['reason'] !== $reason || $row['source'] !== 'feedback') {
                $this->report->fail($name, sprintf('%s is suppressed with reason %s and source %s; expected %s and feedback.', $address, (string) $row['reason'], (string) $row['source'], $reason), $reply);
                continue;
            }
            $this->report->pass($name, sprintf('%s suppressed: reason %s, source feedback (%s).', $address, $reason, (string) $row['id']));
        }
    }

    private function checkWebhooks(): void
    {
        $name = 'Webhook deliveries';
        if (!in_array('webhooks:read', $this->scopes, true)) {
            $this->report->skip($name, 'The key lacks the scope webhooks:read.');

            return;
        }
        $r = $this->api->get("/v1/tenants/$this->tenant/webhooks");
        if (!$r->ok()) {
            $this->report->fail($name, 'The webhook endpoints could not be read.', $r);

            return;
        }
        $endpoints = [];
        $expectAll = false;
        foreach ($r->data() as $endpoint) {
            $types = is_array($endpoint['event_types'] ?? null) ? $endpoint['event_types'] : [];
            $wantsMessages = (bool) array_filter($types, static fn (mixed $t): bool => $t === '*' || (is_string($t) && str_starts_with($t, 'message.')));
            if (($endpoint['state'] ?? '') === 'active' && $wantsMessages && is_string($endpoint['id'] ?? null)) {
                $endpoints[] = $endpoint['id'];
                $expectAll = $expectAll || in_array('*', $types, true) || in_array('message.*', $types, true);
            }
        }
        if ($endpoints === []) {
            $this->report->skip($name, 'The tenant has no active webhook endpoint for message events.');

            return;
        }
        $counts = [];
        $last = $r;
        $this->eventually(function () use ($endpoints, $expectAll, &$counts, &$last): bool {
            $counts = [];
            foreach ($this->sent as $slot => $s) {
                $counts[$slot] = 0;
                foreach ($endpoints as $endpoint) {
                    $last = $this->api->get("/v1/tenants/$this->tenant/webhooks/$endpoint/deliveries", ['q' => $s['id']]);
                    foreach ($last->data() as $delivery) {
                        $counts[$slot] += ($delivery['message_id'] ?? null) === $s['id'] ? 1 : 0;
                    }
                }
            }
            $with = count(array_filter($counts));

            return $expectAll ? $with === count($this->sent) : $with > 0;
        });
        $with = count(array_filter($counts));
        $detail = sprintf('%d deliveries for the run\'s messages across %d endpoint(s); %d of %d messages have one.', array_sum($counts), count($endpoints), $with, count($this->sent));
        if ($expectAll ? $with === count($this->sent) : $with > 0) {
            $this->report->pass($name, $detail);
        } else {
            $this->report->fail($name, $detail . ($expectAll ? ' An endpoint takes every message event, so each message should have one.' : ''), $last);
        }
    }

    private function checkAudit(): void
    {
        $name = 'Audit trail';
        if (!in_array('audit:read', $this->scopes, true)) {
            $this->report->skip($name, 'The key lacks the scope audit:read.');

            return;
        }
        $missing = [];
        $last = null;
        $this->eventually(function () use (&$missing, &$last): bool {
            $missing = [];
            foreach ($this->sent as $s) {
                $last = $this->api->get('/v1/audit-events', ['action' => 'messages.submitted', 'q' => $s['submission']]);
                $found = array_filter($last->data(), static fn (array $e): bool => ($e['target_id'] ?? null) === $s['submission']);
                if ($found === []) {
                    $missing[] = $s['submission'];
                }
            }

            return $missing === [];
        });
        if ($missing === []) {
            $this->report->pass($name, sprintf('messages.submitted is recorded for each of the %d submissions.', count($this->sent)));
        } else {
            $this->report->fail($name, 'No messages.submitted event for ' . implode(', ', $missing) . '.', $last);
        }
    }

    /** @param array<string, int> $before */
    private function checkUsage(string $day, array $before): void
    {
        $delta = [];
        $last = null;
        $need = count($this->sent);
        $this->eventually(function () use ($day, $before, &$delta, &$last, $need): bool {
            $last = $this->api->get('/v1/usage', ['from' => $day, 'to' => gmdate('Y-m-d', (int) $this->waiter->now())]);
            if (!$last->ok()) {
                return false;
            }
            $after = self::totals($last);
            $delta = [];
            foreach (['messages_accepted', 'messages_delivered', 'messages_bounced', 'messages_complained'] as $metric) {
                $delta[$metric] = ($after[$metric] ?? 0) - ($before[$metric] ?? 0);
            }

            return $delta['messages_accepted'] >= $need;
        });
        $name = 'Usage counts';
        if (($delta['messages_accepted'] ?? 0) >= $need) {
            $this->report->pass($name, sprintf('Since the run started: accepted +%d, delivered +%d, bounced +%d, complained +%d (other sending in the tenant at the same time would add to these).', $delta['messages_accepted'], $delta['messages_delivered'], $delta['messages_bounced'], $delta['messages_complained']));
        } else {
            $this->report->fail($name, sprintf('messages_accepted moved by %d since the run started; expected at least %d.', $delta['messages_accepted'] ?? 0, $need), $last);
        }
    }

    /** @return array{0: array<string, mixed>|null, 1: ApiReply} */
    private function activeSuppression(string $address): array
    {
        $r = $this->api->get("/v1/tenants/$this->tenant/suppressions", ['q' => $address]);
        foreach ($r->data() as $row) {
            if (is_string($row['email'] ?? null) && strtolower($row['email']) === $address && ($row['active'] ?? false) === true) {
                return [$row, $r];
            }
        }

        return [null, $r];
    }

    /** @param array<string, mixed> $row */
    private function cleanupLine(array $row): void
    {
        $id = (string) ($row['id'] ?? '');
        $this->report->cleanup(sprintf(
            '%s is suppressed (%s, %s). To release it: in the app, the tenant\'s Suppressions tab, the row\'s ⋮ menu, Delete (the record moves to the Deleted tab). Or with a key that holds suppressions:delete: curl -X DELETE -H "Authorization: Bearer $(cat %s)" %s/v1/tenants/%s/suppressions/%s',
            (string) ($row['email'] ?? ''),
            (string) ($row['reason'] ?? ''),
            $id,
            $this->options->keyFile,
            $this->options->baseUrl,
            $this->tenant,
            $id,
        ));
    }

    /** Runs a probe until it says done, for at most SETTLE_SECONDS, every --interval seconds. */
    private function eventually(callable $probe): void
    {
        $deadline = $this->waiter->now() + self::SETTLE_SECONDS;
        while (!$probe() && $this->waiter->now() < $deadline) {
            $this->waiter->sleep($this->options->interval);
        }
    }

    /** @return array<string, int> */
    private static function totals(ApiReply $r): array
    {
        $totals = $r->json['totals'] ?? [];

        return is_array($totals) ? array_map('intval', array_filter($totals, 'is_int')) : [];
    }

    private function say(string $line): void
    {
        ($this->say)($this->masker->text($line));
    }
}
