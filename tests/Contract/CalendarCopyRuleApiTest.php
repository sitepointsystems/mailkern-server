<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\Api\OpenApi;
use Mailkern\Api\SchemaValidator;
use Mailkern\Http\Request;
use Mailkern\Http\Response;
use Mailkern\Kernel\Services;
use Mailkern\MailServer\CalendarCopyRuleRunTask;
use Mailkern\MailServer\InternalApi;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;

/**
 * The copy rules between two calendars of a mailbox (#1144 S2): made, changed, paused, resumed and removed over the
 * API, MCP and JMAP (as mk-mail hands the calls on); each handed to mk-mail (a fake here; its Go side is tested in
 * internal/caldav and internal/pim) to run at once and every 5 minutes, removed with its copies; a calendar of another
 * mailbox refused; the audit names the calendars and the direction, never an event.
 */
final class CalendarCopyRuleApiTest extends AppTestCase
{
    private const string TOKEN = 'mailkern-test-service-token-0123456789abcdef';
    private const string WORK = '0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d';
    private const string MEETINGS = '1a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d';
    private const string TASKS = '2a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d';
    private const string ELSEWHERE = '3a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d';

    private FakeMailboxData $mail;

    protected function setUp(): void
    {
        parent::setUp();
        $this->services = new Services($this->configWith(['MAILSERVER_SERVICE_TOKEN' => self::TOKEN]), $this->clock);
        $this->mail = new FakeMailboxData();
        $this->services->useMailboxData($this->mail);
        $this->mail->responder = static fn (string $call, array $body): array => match ($call) {
            'calendars/list' => ['status' => 200, 'body' => ['calendars' => $body['mailbox'] === 'other' ? [] : [
                ['id' => self::WORK, 'name' => 'work', 'display_name' => 'Work', 'components' => ['VEVENT', 'VTODO']],
                ['id' => self::MEETINGS, 'name' => 'meetings', 'display_name' => 'Online meetings', 'components' => ['VEVENT']],
                ['id' => self::TASKS, 'name' => 'tasks', 'display_name' => 'Tasks', 'components' => ['VTODO']],
            ]]],
            'calendars/copy-rules/run' => ['status' => 200, 'body' => ['created' => 3, 'updated' => 0, 'removed' => 0, 'unchanged' => 1, 'skipped' => 0]],
            'calendars/copy-rules/remove' => ['status' => 200, 'body' => ['removed' => 3]],
            default => ['status' => 500, 'body' => []],
        };
    }

    /** @return array{0: Tenant, 1: string, 2: \Mailkern\MailServer\Mailbox} */
    private function setUpMailbox(string $address = 'inbox@lists.example'): array
    {
        $tenant = $this->tenant('Acme');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'lists.example', Actor::system());
        $mailbox = $directory->addMailbox($tenant, $address, 'mailkern-mailbox-password', Actor::system(), 5_000_000, null, ['imap', 'smtp', 'jmap']);
        return [$tenant, $mailbox->publicId, $mailbox];
    }

    /** @return list<array{action: string, detail: array<string, mixed>}> */
    private function audits(): array
    {
        return array_map(static fn (array $r): array => ['action' => (string) $r['action'], 'detail' => json_decode((string) $r['detail'], true)],
            $this->db->rows("SELECT action, detail FROM audit_events WHERE action LIKE 'mailbox.calendar_copy_rule%' ORDER BY id"));
    }

    /** @return list<string> the calls that reached mk-mail */
    private function calls(): array
    {
        return array_column($this->mail->calls, 0);
    }

    public function testMadeChangedPausedAndRemovedOverTheApi(): void
    {
        [$tenant, $mailbox] = $this->setUpMailbox();
        $secret = $this->key($tenant, [Scope::CALENDARS_READ, Scope::CALENDARS_WRITE], 'Calendar key')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/calendar-copy-rules";

        $made = $this->http('POST', $base, $secret, ['calendar_a' => self::WORK, 'calendar_b' => self::MEETINGS]);
        self::assertSame(201, $made->status, $made->body);
        $this->assertMatchesResponseSchema('calendar_copy_rules.create', 201, $made->data());
        $rule = $made->data();
        // a new rule is one way, busy only, with all-day events marked busy, and runs at once
        self::assertSame(['a_to_b', 'busy', true, 'active', 1], [$rule['direction'], $rule['detail'], $rule['all_day'], $rule['state'], $rule['version']]);
        self::assertSame([3, 1, null], [$rule['last_run']['created'], $rule['last_run']['unchanged'], $rule['last_run']['error']]);
        $run = $this->mail->calls[1];
        self::assertSame('calendars/copy-rules/run', $run[0]);
        $storeId = $this->db->value('SELECT store_id FROM calendar_copy_rules WHERE public_id = ?', [$rule['id']]);
        self::assertSame(['id' => $storeId, 'a' => self::WORK, 'b' => self::MEETINGS, 'direction' => 'a-to-b', 'detail' => 'busy', 'skip_all_day' => false], $run[1]['rule']);
        self::assertSame('inbox@lists.example', $run[1]['address']);

        $list = $this->http('GET', $base, $secret);
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatchesResponseSchema('calendar_copy_rules.list', 200, $list->data());
        self::assertSame([$rule['id']], array_column($list->data()['data'], 'id'));

        // a change needs the version, runs the rule again with what changed
        self::assertSame(428, $this->http('PATCH', "$base/{$rule['id']}", $secret, ['direction' => 'both'])->status);
        self::assertSame(412, $this->http('PATCH', "$base/{$rule['id']}", $secret, ['direction' => 'both'], ['If-Match' => '"v9"'])->status);
        $changed = $this->http('PATCH', "$base/{$rule['id']}", $secret, ['direction' => 'both', 'detail' => 'whole', 'all_day' => false], ['If-Match' => '"v1"']);
        self::assertSame(200, $changed->status, $changed->body);
        $this->assertMatchesResponseSchema('calendar_copy_rules.update', 200, $changed->data());
        self::assertSame(['both', 'whole', false, 2], [$changed->data()['direction'], $changed->data()['detail'], $changed->data()['all_day'], $changed->data()['version']]);
        $last = $this->mail->calls[count($this->mail->calls) - 1];
        self::assertSame(['calendars/copy-rules/run', 'both', 'whole', true], [$last[0], $last[1]['rule']['direction'], $last[1]['rule']['detail'], $last[1]['rule']['skip_all_day']]);
        // the calendars of a rule do not change
        $moved = $this->http('PATCH', "$base/{$rule['id']}", $secret, ['calendar_b' => self::WORK], ['If-Match' => '"v2"']);
        self::assertSame(422, $moved->status, $moved->body);

        // paused: not run, not by the 5-minute round either
        $before = count($this->mail->calls);
        $paused = $this->http('PATCH', "$base/{$rule['id']}", $secret, ['state' => 'paused'], ['If-Match' => '"v2"']);
        self::assertSame(200, $paused->status, $paused->body);
        self::assertSame('paused', $paused->data()['state']);
        self::assertNotContains('calendars/copy-rules/run', array_slice($this->calls(), $before));
        (new CalendarCopyRuleRunTask($this->services->calendarCopyRuleService()))->run($this->clock->now());
        self::assertNotContains('calendars/copy-rules/run', array_slice($this->calls(), $before));
        $resumed = $this->http('PATCH', "$base/{$rule['id']}", $secret, ['state' => 'active'], ['If-Match' => '"v3"']);
        self::assertSame(200, $resumed->status, $resumed->body);
        self::assertSame('calendars/copy-rules/run', $this->calls()[count($this->mail->calls) - 1]);
        // the 5-minute round runs it
        $before = count($this->mail->calls);
        self::assertSame('run 1, failed 0', (new CalendarCopyRuleRunTask($this->services->calendarCopyRuleService()))->run($this->clock->now()));
        self::assertSame(['calendars/copy-rules/run'], array_slice($this->calls(), $before));

        // removed: the copies first, then the rule
        $gone = $this->http('DELETE', "$base/{$rule['id']}", $secret);
        self::assertSame(204, $gone->status, $gone->body);
        self::assertContains(['calendars/copy-rules/remove', ['tenant' => $run[1]['tenant'], 'mailbox' => $run[1]['mailbox'], 'address' => 'inbox@lists.example', 'rule' => ['id' => $storeId]]], $this->mail->calls);
        self::assertSame(404, $this->http('GET', "$base/{$rule['id']}", $secret)->status);

        self::assertSame([
            'mailbox.calendar_copy_rule_created', 'mailbox.calendar_copy_rule_updated', 'mailbox.calendar_copy_rule_paused',
            'mailbox.calendar_copy_rule_resumed', 'mailbox.calendar_copy_rule_removed',
        ], array_column($this->audits(), 'action'));
        foreach ($this->audits() as $a) {
            self::assertSame(['Work', 'Online meetings'], [$a['detail']['calendar_a'], $a['detail']['calendar_b']], $a['action']);
            self::assertArrayHasKey('direction', $a['detail']);
        }
        self::assertSame(3, $this->audits()[4]['detail']['copies_removed']);
    }

    public function testRefusals(): void
    {
        [$tenant, $mailbox] = $this->setUpMailbox();
        $secret = $this->key($tenant, [Scope::CALENDARS_READ, Scope::CALENDARS_WRITE], 'Calendar key')['secret'];
        $reader = $this->key($tenant, [Scope::CALENDARS_READ], 'Reader')['secret'];
        $base = "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox/calendar-copy-rules";
        $refused = function (array $body, int $status, string $pointerOrCode) use ($base, $secret): void {
            $r = $this->http('POST', $base, $secret, $body);
            self::assertSame($status, $r->status, $r->body);
            self::assertStringContainsString($pointerOrCode, $r->body);
        };
        // a calendar the mailbox does not have (another mailbox's), one without events, the same twice, bad values
        $refused(['calendar_a' => self::WORK, 'calendar_b' => self::ELSEWHERE], 422, '/calendar_b');
        $refused(['calendar_a' => self::WORK, 'calendar_b' => self::TASKS], 422, '/calendar_b');
        $refused(['calendar_a' => self::WORK, 'calendar_b' => self::WORK], 422, 'same_calendar');
        $refused(['calendar_a' => self::WORK, 'calendar_b' => self::MEETINGS, 'direction' => 'sideways'], 422, '/direction');
        $refused(['calendar_a' => self::WORK], 422, '/calendar_b');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM calendar_copy_rules'));
        self::assertSame(403, $this->http('POST', $base, $reader, ['calendar_a' => self::WORK, 'calendar_b' => self::MEETINGS])->status);

        self::assertSame(201, $this->http('POST', $base, $secret, ['calendar_a' => self::WORK, 'calendar_b' => self::MEETINGS])->status);
        // one rule per pair, whichever way round
        $refused(['calendar_a' => self::MEETINGS, 'calendar_b' => self::WORK, 'direction' => 'both'], 409, 'already_exists');
        self::assertSame([], array_values(array_filter($this->audits(), static fn (array $a): bool => $a['action'] !== 'mailbox.calendar_copy_rule_created')));

        // another tenant's key reaches neither the mailbox nor its rules
        $other = $this->key($this->tenant('Other'), [Scope::CALENDARS_READ], 'Theirs')['secret'];
        self::assertSame(404, $this->http('GET', $base, $other)->status);

        // a rule whose run fails is kept, with the reason, and the next round tries again
        $this->mail->answer('calendars/copy-rules/run', 409, ['error' => 'no_events']);
        $id = (string) $this->db->value('SELECT public_id FROM calendar_copy_rules');
        $r = $this->http('PATCH', "$base/$id", $secret, ['detail' => 'whole'], ['If-Match' => '"v1"']);
        self::assertSame(200, $r->status, $r->body);
        self::assertSame('no_events', $r->data()['last_run']['error']);
        // mk-mail cannot remove the copies: the rule stays
        $this->mail->answer('calendars/copy-rules/remove', 500, ['error' => 'store_error']);
        self::assertSame(503, $this->http('DELETE', "$base/$id", $secret)->status);
        self::assertSame(1, (int) $this->db->value('SELECT COUNT(*) FROM calendar_copy_rules'));
    }

    public function testOverMcp(): void
    {
        [$tenant, $mailbox] = $this->setUpMailbox();
        $key = $this->key($tenant, [Scope::CALENDARS_READ, Scope::CALENDARS_WRITE], 'Agent key');
        $names = array_column($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/list'], $key['actor'])['result']['tools'] ?? [], 'name');
        foreach (['calendar_copy_rules_list', 'calendar_copy_rules_get', 'calendar_copy_rules_create', 'calendar_copy_rules_update', 'calendar_copy_rules_delete'] as $tool) {
            self::assertContains($tool, $names);
        }
        $call = function (string $name, array $arguments) use ($key): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $arguments]], $key['actor']);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        };
        $where = ['tenant' => $tenant->publicId, 'mailbox' => $mailbox];
        $made = $call('calendar_copy_rules_create', $where + ['calendar_a' => self::MEETINGS, 'calendar_b' => self::WORK, 'direction' => 'b_to_a']);
        self::assertFalse($made['isError'] ?? false, json_encode($made) ?: '');
        $id = $made['structuredContent']['id'];
        $paused = $call('calendar_copy_rules_update', $where + ['rule' => $id, 'version' => 1, 'state' => 'paused']);
        self::assertFalse($paused['isError'] ?? false, json_encode($paused) ?: '');
        self::assertSame('paused', $paused['structuredContent']['state']);
        $gone = $call('calendar_copy_rules_delete', $where + ['rule' => $id]);
        self::assertFalse($gone['isError'] ?? false, json_encode($gone) ?: '');
        self::assertSame(0, (int) $this->db->value('SELECT COUNT(*) FROM calendar_copy_rules'));
    }

    /** @param array<string, mixed> $args @return array<string, mixed> */
    private function jmap(\Mailkern\MailServer\Mailbox $mailbox, string $method, array $args): array
    {
        $raw = json_encode([
            'mailbox' => ['address' => $mailbox->address, 'store' => ['tenant' => $mailbox->tenantStoreId, 'mailbox' => $mailbox->storeId]],
            'method' => $method, 'arguments' => (object) $args,
        ], JSON_THROW_ON_ERROR);
        $h = ['authorization' => 'Bearer ' . self::TOKEN, 'content-type' => 'application/json'];
        $r = $this->services->httpKernel()->handle(new Request('POST', '/internal/v1/calendar-copy-rules/jmap', 'int-' . bin2hex(random_bytes(4)), $h, [], $raw, [], [], '172.18.0.5', InternalApi::DEFAULT_PORT));
        self::assertSame(200, $r->status, $r->body);
        $this->assertInternal($r);
        return $r->data();
    }

    private function assertInternal(Response $r): void
    {
        $op = (new OpenApi(dirname(__DIR__, 2) . '/openapi/internal.yaml'))->operation('internalCalendarCopyRulesCall');
        $errors = (new SchemaValidator())->errors(json_decode($r->body, false, 512, JSON_THROW_ON_ERROR), $op->responses['200'] ?? []);
        self::assertSame([], $errors, $r->body);
    }

    public function testOverJmapTheMailboxsOwnRulesOnly(): void
    {
        [, , $mailbox] = $this->setUpMailbox();
        $made = $this->jmap($mailbox, 'CalendarCopyRule/set', ['create' => [
            'k1' => ['calendarA' => self::WORK, 'calendarB' => self::MEETINGS, 'direction' => 'both'],
            'k2' => ['calendarA' => self::WORK, 'calendarB' => self::ELSEWHERE],
            'k3' => ['calendarA' => self::MEETINGS, 'calendarB' => self::WORK],
        ]])['response'];
        $id = $made['created']['k1']['id'];
        self::assertSame(['both', 'busy', true, 'active', 3], [$made['created']['k1']['direction'], $made['created']['k1']['detail'], $made['created']['k1']['allDay'], $made['created']['k1']['state'], $made['created']['k1']['lastRun']['created']]);
        self::assertSame(['invalidProperties', ['calendarB']], [$made['notCreated']['k2']['type'], $made['notCreated']['k2']['properties']]);
        self::assertSame('alreadyExists', $made['notCreated']['k3']['type']);

        $got = $this->jmap($mailbox, 'CalendarCopyRule/get', ['ids' => null])['response'];
        self::assertSame([$id], array_column($got['list'], 'id'));
        $set = $this->jmap($mailbox, 'CalendarCopyRule/set', ['update' => [$id => ['state' => 'paused'], 'ccr_00000000000000000000000000' => ['state' => 'paused']]])['response'];
        self::assertArrayHasKey($id, $set['updated']);
        self::assertSame('notFound', $set['notUpdated']['ccr_00000000000000000000000000']['type']);
        self::assertSame('paused', $this->db->value('SELECT state FROM calendar_copy_rules WHERE public_id = ?', [$id]));

        // another mailbox of the tenant does not see or reach it
        $directory = $this->services->mailDirectory();
        $tenant = $this->services->tenantRepository()->find((string) $this->db->value('SELECT t.public_id FROM tenants t JOIN mailboxes m ON m.tenant_id = t.id WHERE m.public_id = ?', [$mailbox->publicId]));
        self::assertNotNull($tenant);
        $second = $directory->addMailbox($tenant, 'second@lists.example', 'mailkern-mailbox-password', Actor::system(), 5_000_000, null, ['imap', 'smtp', 'jmap']);
        self::assertSame([], $this->jmap($second, 'CalendarCopyRule/get', ['ids' => null])['response']['list']);
        self::assertSame('notFound', $this->jmap($second, 'CalendarCopyRule/set', ['destroy' => [$id]])['response']['notDestroyed'][$id]['type']);

        self::assertSame([$id], $this->jmap($mailbox, 'CalendarCopyRule/set', ['destroy' => [$id]])['response']['destroyed']);
        self::assertSame(['mailbox.calendar_copy_rule_created', 'mailbox.calendar_copy_rule_paused', 'mailbox.calendar_copy_rule_removed'], array_column($this->audits(), 'action'));
        self::assertSame('invalidArguments', $this->jmap($mailbox, 'CalendarCopyRule/get', ['sort' => []])['error']['type']);
    }
}
