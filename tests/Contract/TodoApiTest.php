<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Contract;

use Mailkern\MailServer\CurlMailboxData;
use Mailkern\MailServer\MailboxData;
use Mailkern\MailServer\TodoService;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Role;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\FakeMailboxData;

/**
 * A mailbox's todos and their comments (#1081, slice T2 of docs/TODOS.md): the /v1 routes and MCP tools on mk-mail's
 * internal calls (a fake here; the Go side is tested in internal/caldav and internal/pim), the two scopes, the author
 * of a comment, and an audit log without content.
 */
final class TodoApiTest extends AppTestCase
{
    private const string ONE = 'ev0f3a5c7e9b1d2f4a6c8e0b2d4f6a8c0e';
    private const string SUBTASK = 'ev1f3a5c7e9b1d2f4a6c8e0b2d4f6a8c0e';
    private const string COMMENT = 'tc4d1e8a90b7c24f5e8a1b3c5d7e9f0a2b';
    private const string V1 = '0123456789abcdef0123456789abcdef';
    private const string V2 = 'fedcba9876543210fedcba9876543210';
    private const array ZONE = ['time_zone' => 'Europe/Copenhagen'];

    private FakeMailboxData $mail;

    protected function setUp(): void
    {
        parent::setUp();
        $this->mail = new FakeMailboxData();
        $this->services->useMailboxData($this->mail);
    }

    /**
     * @param array<string, mixed> $with
     * @return array<string, mixed> a todo as mk-mail answers it
     */
    private static function todo(array $with = []): array
    {
        return $with + [
            'id' => self::ONE, 'uid' => 'todo-uid-1', 'title' => 'Secret title', 'description' => "Secret description\nline two", 'priority' => 'high',
            'due' => '2026-12-14T14:00:00Z', 'tags' => ['Secret tag'], 'parent' => null, 'done' => false, 'completed_at' => null,
            'created_at' => '2026-12-13T09:30:00Z', 'updated_at' => '2026-12-13T10:02:11Z', 'recurring' => false, 'subtask_count' => 2,
            'open_subtask_count' => 1, 'comment_count' => 1, 'last_comment_at' => '2026-12-13T10:05:42.118Z', 'version' => self::V1,
        ];
    }

    /**
     * @param array<string, mixed> $with
     * @return array<string, mixed> a comment as mk-mail answers it
     */
    private static function comment(array $with = []): array
    {
        return $with + [
            'id' => self::COMMENT, 'todo' => self::ONE, 'author' => ['kind' => 'key', 'id' => 'key_01EXAMPLE', 'name' => 'Agent'], 'mine' => true,
            'created_at' => '2026-12-13T10:05:42.118Z', 'edited_at' => null, 'text' => 'Secret comment',
        ];
    }

    public function testOnlyOwnersAndNamedKeys(): void
    {
        foreach ([Scope::TODOS_READ, Scope::TODOS_WRITE] as $scope) {
            self::assertContains($scope, Role::scopes(Role::OWNER));
            self::assertNotContains($scope, Role::scopes(Role::MEMBER));
            self::assertNotContains($scope, Role::scopes(Role::VIEWER));
            self::assertNotContains($scope, Scope::DEFAULT);
            self::assertArrayHasKey($scope, Scope::LABELS);
        }
        [$tenant, $mailbox, $base] = $this->place();
        $this->mail->responder = static fn (string $call): array => match ($call) {
            'todos/list' => ['status' => 200, 'body' => ['todos' => [], 'total' => 0, 'next' => -1]],
            'todos/create' => ['status' => 200, 'body' => self::todo()],
            default => ['status' => 500, 'body' => []],
        };
        $routes = [
            ['GET', '/todos', null, 'r'], ['POST', '/todos', ['title' => 'x'], 'w'], ['GET', '/todos/' . self::ONE, null, 'r'],
            ['PATCH', '/todos/' . self::ONE, ['title' => 'x'], 'w'], ['DELETE', '/todos/' . self::ONE, null, 'w'],
            ['POST', '/todos/' . self::ONE . '/complete', null, 'w'], ['POST', '/todos/' . self::ONE . '/reopen', null, 'w'],
            ['GET', '/todo-tags', null, 'r'], ['GET', '/todo-comments', null, 'r'], ['POST', '/todo-comments', ['todo' => self::ONE, 'text' => 'x'], 'w'],
            ['PATCH', '/todo-comments/' . self::COMMENT, ['text' => 'x'], 'w'], ['DELETE', '/todo-comments/' . self::COMMENT, null, 'w'],
        ];
        $member = $this->signIn($this->member($tenant, 'member'));
        $viewer = $this->signIn($this->member($tenant, 'viewer'));
        $reader = $this->key($tenant, [Scope::TODOS_READ], 'Reader')['secret'];
        $writer = $this->key($tenant, [Scope::TODOS_WRITE], 'Writer')['secret'];
        foreach ($routes as [$method, $path, $body, $needs]) {
            self::assertSame(403, $this->httpAs($member, $method, $base . $path, $body)->status, "member $method $path");
            self::assertSame(403, $this->httpAs($viewer, $method, $base . $path, $body)->status, "viewer $method $path");
            // a key that only reads cannot write, and one that only writes cannot read
            $refused = $this->http($method, $base . $path, $needs === 'w' ? $reader : $writer, $body);
            self::assertSame([403, 'missing_scope'], [$refused->status, $refused->data()['code'] ?? null], "$method $path");
        }
        self::assertSame([], $this->mail->calls, 'nothing refused reached the mail server');

        $owner = $this->signIn($this->member($tenant, 'owner'));
        self::assertSame(200, $this->httpAs($owner, 'GET', "$base/todos", query: self::ZONE)->status);
        self::assertSame(200, $this->http('GET', "$base/todos", $reader, query: self::ZONE)->status);
        self::assertSame(201, $this->http('POST', "$base/todos", $writer, ['title' => 'x'])->status);
        $other = $this->key($this->tenant('Other'), Scope::ALL, 'Theirs')['secret'];
        self::assertSame(404, $this->http('GET', "$base/todos", $other, query: self::ZONE)->status);
        self::assertSame(404, $this->http('GET', "/v1/tenants/{$tenant->publicId}/mailboxes/mbx_00000000000000000000000000/todos", $reader, query: self::ZONE)->status);
    }

    public function testListTagsAndOne(): void
    {
        [$tenant, $mailbox, $base] = $this->place();
        $secret = $this->key($tenant, [Scope::TODOS_READ], 'Reader')['secret'];
        $store = $this->db->row('SELECT t.mail_store_id AS tenant, m.store_id AS mailbox FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.public_id = ?', [$mailbox]);

        $summary = array_diff_key(self::todo(), ['description' => 1]) + ['has_description' => true, 'overdue' => true];
        $this->mail->answer('todos/list', 200, ['todos' => [$summary, ['id' => '../not-an-id']], 'total' => 70, 'next' => 50]);
        $list = $this->http('GET', "$base/todos", $secret, query: self::ZONE);
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatchesResponseSchema('todos.list', 200, $list->data());
        self::assertSame([70, 'o50', 1], [$list->data()['total'], $list->data()['next_cursor'], count($list->data()['data'])]);
        $t = $list->data()['data'][0];
        self::assertSame(['todo_summary', self::ONE, $mailbox, 'Secret title', true, true, ['Secret tag']], [$t['object'], $t['id'], $t['mailbox_id'], $t['title'], $t['has_description'], $t['overdue'], $t['tags']]);
        self::assertSame(['todos/list', $store + ['time_zone' => 'Europe/Copenhagen', 'offset' => 0, 'limit' => 50]], $this->mail->calls[0]);

        // every condition, as HTTP sends it
        $this->mail->answer('todos/list', 200, ['todos' => [], 'total' => 0, 'next' => -1]);
        $page = $this->http('GET', "$base/todos", $secret, query: self::ZONE + ['view' => 'no_deadline', 'tag' => 'Work', 'parent' => self::ONE, 'done' => 'false', 'q' => 'rapport', 'limit' => '200', 'cursor' => 'o50']);
        self::assertSame([200, null], [$page->status, $page->data()['next_cursor']], $page->body);
        self::assertSame(['time_zone' => 'Europe/Copenhagen', 'offset' => 50, 'limit' => 200, 'view' => 'no_deadline', 'tag' => 'Work', 'parent' => self::ONE, 'done' => false, 'q' => 'rapport'], array_diff_key($this->mail->calls[1][1], $store));

        // refused before mk-mail is asked, by the field's name
        foreach ([
            ['/time_zone', []], ['/time_zone', ['time_zone' => 'Not a zone!']], ['/view', self::ZONE + ['view' => 'soon']], ['/parent', self::ZONE + ['parent' => 'x']],
            ['/done', self::ZONE + ['done' => 'yes']], ['/q', self::ZONE + ['q' => str_repeat('x', 201)]], ['/q', self::ZONE + ['q' => "\xff"]],
            ['/tag', self::ZONE + ['tag' => ['a']]], ['/limit', self::ZONE + ['limit' => '201']], ['/cursor', self::ZONE + ['cursor' => '50']],
        ] as [$pointer, $query]) {
            $r = $this->http('GET', "$base/todos", $secret, query: $query);
            self::assertSame([422, [$pointer]], [$r->status, array_column($r->data()['errors'] ?? [], 'pointer')], $r->body);
        }
        self::assertSame(422, $this->http('GET', "$base/todo-tags", $secret)->status);
        self::assertCount(2, $this->mail->calls);
        // a name that only looks like a zone is mk-mail's to refuse
        $this->mail->answer('todos/list', 422, ['error' => 'invalid_field', 'field' => 'time_zone', 'too_long' => false]);
        $r = $this->http('GET', "$base/todos", $secret, query: ['time_zone' => 'Mars/Base']);
        self::assertSame([422, '/time_zone'], [$r->status, $r->data()['errors'][0]['pointer'] ?? null]);

        $this->mail->answer('todos/get', 200, self::todo());
        $one = $this->http('GET', "$base/todos/" . self::ONE, $secret);
        self::assertSame(200, $one->status, $one->body);
        $this->assertMatchesResponseSchema('todos.get', 200, $one->data());
        self::assertSame(["Secret description\nline two", self::V1, '2026-12-14T14:00:00Z'], [$one->data()['description'], $one->data()['version'], $one->data()['due']]);
        $calls = count($this->mail->calls);
        self::assertSame(404, $this->http('GET', "$base/todos/not-an-id", $secret)->status);
        self::assertCount($calls, $this->mail->calls);

        $counts = ['open' => 5, 'today' => 2, 'overdue' => 1, 'tomorrow' => 1, 'coming' => 2, 'no_deadline' => 1, 'done' => 30];
        $this->mail->answer('todos/tags', 200, ['all' => $counts, 'tags' => [['tag' => 'Work'] + $counts]]);
        $tags = $this->http('GET', "$base/todo-tags", $secret, query: self::ZONE);
        self::assertSame(200, $tags->status, $tags->body);
        $this->assertMatchesResponseSchema('todo_tags.list', 200, $tags->data());
        self::assertSame(['all' => $counts, 'data' => [['tag' => 'Work'] + $counts], 'next_cursor' => null], $tags->data());

        self::assertSame(0, $this->audits(), 'reading is not in the audit log');
    }

    public function testEveryWriteIsAuditedWithoutItsContent(): void
    {
        [$tenant, $mailbox, $base] = $this->place();
        $key = $this->key($tenant, [Scope::TODOS_READ, Scope::TODOS_WRITE], 'Nexus');
        $secret = $key['secret'];
        $one = "$base/todos/" . self::ONE;

        $fields = ['title' => 'Secret title', 'description' => 'Secret description', 'priority' => 'high', 'due' => '2026-12-14', 'tags' => ['Secret tag'], 'parent' => null];
        $this->mail->answer('todos/create', 200, self::todo());
        $made = $this->http('POST', "$base/todos", $secret, $fields);
        self::assertSame(201, $made->status, $made->body);
        $this->assertMatchesResponseSchema('todos.create', 201, $made->data());
        self::assertSame(['address' => 'inbox@lists.example'] + $fields, array_diff_key(end($this->mail->calls)[1], ['tenant' => 1, 'mailbox' => 1]));
        self::assertSame(['todo_id' => self::ONE, 'via' => 'todos.create'], $this->audit('mailbox.todo_created', $mailbox));

        // only the fields whose value changed are named
        $this->mail->answer('todos/get', 200, self::todo());
        $this->mail->answer('todos/update', 200, self::todo(['title' => 'Secret new title', 'due' => null, 'version' => self::V2]));
        $changed = $this->http('PATCH', $one, $secret, ['title' => 'Secret new title', 'priority' => 'high', 'due' => null, 'version' => self::V1]);
        self::assertSame(200, $changed->status, $changed->body);
        $this->assertMatchesResponseSchema('todos.update', 200, $changed->data());
        self::assertSame(['title' => 'Secret new title', 'priority' => 'high', 'due' => null, 'version' => self::V1], array_diff_key(end($this->mail->calls)[1], ['tenant' => 1, 'mailbox' => 1, 'address' => 1, 'todo' => 1]));
        self::assertSame(['todo_id' => self::ONE, 'fields' => ['title', 'due'], 'via' => 'todos.update'], $this->audit('mailbox.todo_updated', $mailbox));

        $this->mail->answer('todos/get', 200, self::todo());
        $this->mail->answer('todos/complete', 200, self::todo(['done' => true, 'version' => self::V2]));
        $done = $this->http('POST', "$one/complete", $secret, ['subtasks' => 'complete']);
        self::assertSame([200, true], [$done->status, $done->data()['done'] ?? null], $done->body);
        $this->assertMatchesResponseSchema('todos.complete', 200, $done->data());
        self::assertSame('complete', end($this->mail->calls)[1]['subtasks']);
        self::assertSame(['todo_id' => self::ONE, 'subtasks' => 'complete', 'via' => 'todos.complete'], $this->audit('mailbox.todo_completed', $mailbox));

        $this->mail->answer('todos/get', 200, self::todo(['done' => true]));
        $this->mail->answer('todos/reopen', 200, self::todo(['version' => self::V2]));
        $open = $this->http('POST', "$one/reopen", $secret);
        self::assertSame(200, $open->status, $open->body);
        $this->assertMatchesResponseSchema('todos.reopen', 200, $open->data());
        self::assertSame(['todo_id' => self::ONE, 'via' => 'todos.reopen'], $this->audit('mailbox.todo_reopened', $mailbox));

        // what was so already changes nothing and is not recorded; the body of complete may be left out
        $before = $this->audits();
        $this->mail->answer('todos/get', 200, self::todo(['done' => true]));
        $this->mail->answer('todos/complete', 200, self::todo(['done' => true]));
        $same = $this->http('POST', "$one/complete", $secret);
        self::assertSame(200, $same->status, $same->body);
        self::assertArrayNotHasKey('subtasks', end($this->mail->calls)[1]);
        self::assertSame($before, $this->audits());

        $this->mail->answer('todos/delete', 200, ['deleted' => self::ONE]);
        $gone = $this->http('DELETE', $one, $secret, query: ['subtasks' => 'leave']);
        self::assertSame([204, ''], [$gone->status, $gone->body]);
        self::assertSame(['todo_id' => self::ONE, 'subtasks' => 'leave', 'via' => 'todos.delete'], $this->audit('mailbox.todo_deleted', $mailbox));

        $this->mail->answer('todo-comments/create', 200, self::comment());
        $said = $this->http('POST', "$base/todo-comments", $secret, ['todo' => self::ONE, 'text' => 'Secret comment']);
        self::assertSame(201, $said->status, $said->body);
        $this->assertMatchesResponseSchema('todo_comments.create', 201, $said->data());
        $ids = ['todo_id' => self::ONE, 'comment_id' => self::COMMENT];
        self::assertSame($ids + ['via' => 'todo_comments.create'], $this->audit('mailbox.todo_comment_created', $mailbox));
        $this->mail->answer('todo-comments/update', 200, self::comment(['text' => 'Secret edit', 'edited_at' => '2026-12-13T10:06:00.000Z']));
        $edited = $this->http('PATCH', "$base/todo-comments/" . self::COMMENT, $secret, ['text' => 'Secret edit']);
        self::assertSame([200, 'Secret edit'], [$edited->status, $edited->data()['text'] ?? null], $edited->body);
        $this->assertMatchesResponseSchema('todo_comments.update', 200, $edited->data());
        self::assertSame($ids + ['via' => 'todo_comments.update'], $this->audit('mailbox.todo_comment_updated', $mailbox));
        $this->mail->answer('todo-comments/delete', 200, self::comment());
        self::assertSame(204, $this->http('DELETE', "$base/todo-comments/" . self::COMMENT, $secret)->status);
        self::assertSame($ids + ['via' => 'todo_comments.delete'], $this->audit('mailbox.todo_comment_deleted', $mailbox));

        self::assertSame(8, $this->audits());
        foreach ($this->db->rows("SELECT * FROM audit_events WHERE action LIKE 'mailbox.todo%'") as $row) {
            self::assertStringNotContainsStringIgnoringCase('secret', json_encode($row, JSON_THROW_ON_ERROR));
            self::assertStringStartsWith('Nexus (mk_', $row['actor_label']);
        }
    }

    public function testTheAuthorOfACommentIsTheLogin(): void
    {
        [$tenant, , $base] = $this->place();
        $key = $this->key($tenant, [Scope::TODOS_READ, Scope::TODOS_WRITE], 'Nexus');
        $this->mail->responder = static fn (string $call, array $body): array => ['status' => 200, 'body' => self::comment(['author' => $body['author']])];
        $path = "$base/todo-comments";
        $by = function () : array {
            return end($this->mail->calls)[1]['author'];
        };

        // a key: its id and its label
        $said = $this->http('POST', $path, $key['secret'], ['todo' => self::ONE, 'text' => 'x']);
        self::assertSame(['kind' => 'key', 'id' => $key['id'], 'name' => 'Nexus'], $said->data()['author'], $said->body);
        // never the request's word for it
        $calls = count($this->mail->calls);
        self::assertSame(422, $this->http('POST', $path, $key['secret'], ['todo' => self::ONE, 'text' => 'x', 'author' => ['kind' => 'person', 'id' => 'usr_x', 'name' => 'Someone']])->status);
        self::assertCount($calls, $this->mail->calls);

        // an owner: their id and address, the same for an edit and a delete
        $owner = $this->member($tenant, 'owner', 'owner@example.com');
        $person = ['kind' => 'person', 'id' => $owner->publicId, 'name' => 'owner@example.com'];
        $session = $this->signIn($owner);
        $this->httpAs($session, 'POST', $path, ['todo' => self::ONE, 'text' => 'x']);
        self::assertSame($person, $by());
        $this->httpAs($session, 'PATCH', "$path/" . self::COMMENT, ['text' => 'x']);
        self::assertSame($person, $by());
        $this->httpAs($session, 'DELETE', "$path/" . self::COMMENT);
        self::assertSame($person, $by());

        // an operator viewing as the owner writes as themselves, so the owner's comments stay the owner's
        $operator = $this->operator('support@example.com');
        $viewing = Actor::user($owner->id, $owner->publicId, $owner->email, false, '10.0.0.1', $this->actorFor($owner)->tenants, [
            'id' => 'vas_x', 'operator_id' => $operator->id, 'operator_public_id' => $operator->publicId, 'operator_email' => $operator->email, 'expires_at' => '2026-12-31 00:00:00',
        ]);
        $mailbox = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE tenant_id = ? LIMIT 1', [$tenant->id]);
        $this->services->todoService()->addComment($viewing, $tenant->publicId, $mailbox, ['todo' => self::ONE, 'text' => 'x']);
        self::assertSame(['kind' => 'person', 'id' => $operator->publicId, 'name' => 'support@example.com as owner@example.com'], $by());

        // a managing tenant's key is an author of its own in the child, and not named there (the audit trail's rule)
        $parent = Actor::apiKey(999, 'key_PARENT', 'Parent secret label', 998, 'tnt_PARENT', [Scope::TODOS_READ, Scope::TODOS_WRITE], null, [$tenant->id], 'Parent secret label');
        $this->services->todoService()->addComment($parent, $tenant->publicId, $mailbox, ['todo' => self::ONE, 'text' => 'x']);
        self::assertSame(['kind' => 'key', 'id' => 'key_PARENT', 'name' => 'API key of the managing tenant'], $by());

        // someone else's comment
        $this->mail->answer('todo-comments/update', 403, ['error' => 'not_the_author']);
        $this->mail->answer('todo-comments/delete', 403, ['error' => 'not_the_author']);
        $before = $this->audits();
        foreach ([['PATCH', ['text' => 'x']], ['DELETE', null]] as [$method, $body]) {
            $r = $this->http($method, "$path/" . self::COMMENT, $key['secret'], $body);
            self::assertSame([403, 'not_the_author'], [$r->status, $r->data()['code'] ?? null], $r->body);
        }
        self::assertSame($before, $this->audits());
    }

    public function testCommentsSinceAMoment(): void
    {
        [$tenant, , $base] = $this->place();
        $key = $this->key($tenant, [Scope::TODOS_READ], 'Nexus');
        $this->mail->answer('todo-comments/list', 200, ['comments' => [self::comment(['mine' => false, 'edited_at' => '2026-12-13T11:00:00.001Z'])], 'total' => 3, 'next' => 1]);
        $list = $this->http('GET', "$base/todo-comments", $key['secret'], query: ['since' => '2026-12-13T11:05:42.118+01:00', 'limit' => '1']);
        self::assertSame(200, $list->status, $list->body);
        $this->assertMatchesResponseSchema('todo_comments.list', 200, $list->data());
        self::assertSame([3, 'o1', false, 'Secret comment'], [$list->data()['total'], $list->data()['next_cursor'], $list->data()['data'][0]['mine'], $list->data()['data'][0]['text']]);
        // in UTC with its milliseconds, and the caller, for mine
        self::assertSame(
            ['author' => ['kind' => 'key', 'id' => $key['id'], 'name' => 'Nexus'], 'offset' => 0, 'limit' => 1, 'since' => '2026-12-13T10:05:42.118Z'],
            array_diff_key($this->mail->calls[0][1], ['tenant' => 1, 'mailbox' => 1]),
        );

        $this->mail->answer('todo-comments/list', 200, ['comments' => [], 'total' => 0, 'next' => -1]);
        self::assertSame(200, $this->http('GET', "$base/todo-comments", $key['secret'], query: ['todo' => self::ONE])->status);
        self::assertSame(self::ONE, $this->mail->calls[1][1]['todo']);
        self::assertArrayNotHasKey('since', $this->mail->calls[1][1]);
        foreach ([['since' => 'yesterday'], ['since' => '1969-12-31T23:59:59Z'], ['since' => '2026-12-13'], ['todo' => 'x'], ['limit' => '0']] as $bad) {
            self::assertSame(422, $this->http('GET', "$base/todo-comments", $key['secret'], query: $bad)->status, json_encode($bad) ?: '');
        }
        self::assertCount(2, $this->mail->calls);
    }

    public function testWhatIsRefused(): void
    {
        [$tenant, $mailbox, $base] = $this->place();
        $secret = $this->key($tenant, [Scope::TODOS_READ, Scope::TODOS_WRITE], 'Nexus')['secret'];
        $one = "$base/todos/" . self::ONE;

        // before mk-mail is asked
        foreach ([
            ['/title', []], ['/title', ['title' => '']], ['/title', ['title' => str_repeat('é', 600)]], ['/description', ['title' => 'x', 'description' => str_repeat('é', 40000)]],
            ['/priority', ['title' => 'x', 'priority' => 'urgent']], ['/due', ['title' => 'x', 'due' => '']], ['/tags', ['title' => 'x', 'tags' => array_fill(0, 51, 'a')]],
            ['/parent', ['title' => 'x', 'parent' => 'not-an-id']], ['/done', ['title' => 'x', 'done' => true]], ['/uid', ['title' => 'x', 'uid' => 'mine']],
        ] as [$pointer, $body]) {
            $r = $this->http('POST', "$base/todos", $secret, (object) $body);
            self::assertSame([422, $pointer], [$r->status, $r->data()['errors'][0]['pointer'] ?? null], $r->body);
        }
        self::assertSame(422, $this->http('PATCH', $one, $secret, ['title' => 'x', 'version' => 'NOT-HEX'])->status);
        self::assertSame(422, $this->http('PATCH', $one, $secret, ['title' => 'x', 'version' => 3])->status);
        self::assertSame(422, $this->http('POST', "$one/complete", $secret, ['subtasks' => 'destroy'])->status);
        self::assertSame(422, $this->http('DELETE', $one, $secret, query: ['subtasks' => 'complete'])->status);
        self::assertSame(422, $this->http('POST', "$base/todo-comments", $secret, ['todo' => self::ONE, 'text' => str_repeat('é', 9000)])->status);
        self::assertSame(404, $this->http('POST', "$base/todo-comments", $secret, ['todo' => 'not-an-id', 'text' => 'x'])->status);
        self::assertSame(404, $this->http('DELETE', "$base/todo-comments/not-an-id", $secret)->status);
        self::assertSame([], $this->mail->calls);

        // by mk-mail; none of it is audited
        $this->mail->responder = static fn (string $call): array => ['status' => 200, 'body' => self::todo()];
        $patch = fn (): \Mailkern\Http\Response => $this->http('PATCH', $one, $secret, ['title' => 'x']);
        foreach ([
            [409, ['error' => 'changed'], 409, 'changed'], [409, ['error' => 'recurring'], 409, 'recurring'], [409, ['error' => 'limit_reached'], 409, 'limit_reached'],
            [409, ['error' => 'refused'], 409, 'refused'], [404, ['error' => 'not_found'], 404, 'not_found'], [429, ['error' => 'busy'], 429, 'too_many_requests'],
            [422, ['error' => 'invalid_field', 'field' => 'title', 'too_long' => false], 422, 'validation_failed'], [400, ['error' => 'invalid_request'], 503, 'mail_server_error'],
            [500, ['error' => 'store_error'], 503, 'mail_server_error'], [503, ['error' => 'todos_unavailable'], 503, 'todos_unavailable'],
        ] as [$status, $body, $want, $code]) {
            $this->mail->answer('todos/update', $status, $body);
            $r = $patch();
            self::assertSame([$want, $code], [$r->status, $r->data()['code'] ?? null], $r->body);
            $this->assertMatchesResponseSchema('todos.update', $want, $r->data());
        }
        $this->mail->answer('todos/update', 422, ['error' => 'invalid_field', 'field' => 'due', 'too_long' => false]);
        self::assertSame('/due', $patch()->data()['errors'][0]['pointer']);
        $this->mail->answer('todos/update', 422, ['error' => 'invalid_field', 'field' => 'tags', 'too_long' => true]);
        self::assertSame(['/tags', 'max_length'], [($e = $patch()->data()['errors'][0])['pointer'], $e['code']]);
        $this->mail->answer('todos/complete', 409, ['error' => 'open_subtasks']);
        self::assertSame('open_subtasks', $this->http('POST', "$one/complete", $secret)->data()['code']);
        $this->mail->answer('todos/delete', 409, ['error' => 'has_subtasks']);
        self::assertSame('has_subtasks', $this->http('DELETE', $one, $secret)->data()['code']);
        $this->mail->fail = true;
        self::assertSame('mail_server_unavailable', $patch()->data()['code']);
        $this->mail->fail = false;
        self::assertSame(0, $this->audits());

        // a shared mailbox has no todos, for reading either; a deleted one is read and not written
        $shared = $this->services->sharedMailboxService()->create($this->operatorActor(), $tenant->publicId, ['address' => 'team@lists.example', 'members' => ['inbox@lists.example']])->publicId;
        $this->services->mailboxService()->delete(Actor::system(), $tenant->publicId, $mailbox);
        $calls = count($this->mail->calls);
        $sharedBase = "/v1/tenants/{$tenant->publicId}/mailboxes/$shared";
        foreach ([$this->http('GET', "$sharedBase/todos", $secret, query: self::ZONE), $this->http('GET', "$sharedBase/todo-comments", $secret), $this->http('POST', "$sharedBase/todos", $secret, ['title' => 'x'])] as $r) {
            self::assertSame([409, 'shared_mailbox'], [$r->status, $r->data()['code'] ?? null], $r->body);
        }
        foreach ([$this->http('POST', "$base/todos", $secret, ['title' => 'x']), $patch(), $this->http('DELETE', $one, $secret), $this->http('POST', "$base/todo-comments", $secret, ['todo' => self::ONE, 'text' => 'x'])] as $r) {
            self::assertSame([409, 'mailbox_deleted'], [$r->status, $r->data()['code'] ?? null], $r->body);
        }
        self::assertCount($calls, $this->mail->calls);
        self::assertSame(200, $this->http('GET', $one, $secret)->status);
    }

    public function testOverMcp(): void
    {
        [$tenant, $mailbox] = $this->place();
        $key = $this->key($tenant, [Scope::TODOS_READ, Scope::TODOS_WRITE], 'Nexus');
        $tools = array_column($this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/list'], $key['actor'])['result']['tools'] ?? [], null, 'name');
        foreach (['todos_list', 'todos_get', 'todos_create', 'todos_update', 'todos_complete', 'todos_reopen', 'todos_delete', 'todo_tags_list', 'todo_comments_list', 'todo_comments_create', 'todo_comments_update', 'todo_comments_delete'] as $tool) {
            self::assertArrayHasKey($tool, $tools);
        }
        self::assertSame(['tenant', 'mailbox', 'time_zone'], $tools['todos_list']['inputSchema']['required']);
        self::assertSame(['tenant', 'mailbox', 'todo'], $tools['todos_update']['inputSchema']['required'], 'the version is optional');
        self::assertSame('string', $tools['todos_update']['inputSchema']['properties']['version']['type']);
        self::assertArrayNotHasKey('version', $tools['todo_comments_update']['inputSchema']['properties']);

        $at = ['tenant' => $tenant->publicId, 'mailbox' => $mailbox];
        $call = function (string $name, array $arguments) use ($key, $at): array {
            $answer = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => $name, 'arguments' => $at + $arguments]], $key['actor']);
            return json_decode(json_encode($answer, JSON_THROW_ON_ERROR), true)['result'];
        };
        $this->mail->responder = static fn (string $path, array $body): array => ['status' => 200, 'body' => match (true) {
            $path === 'todos/list' => ['todos' => [], 'total' => 0, 'next' => -1],
            $path === 'todos/tags' => ['all' => [], 'tags' => []],
            $path === 'todo-comments/list' => ['comments' => [self::comment()], 'total' => 1, 'next' => -1],
            str_starts_with($path, 'todo-comments/') => self::comment(['author' => $body['author']]),
            default => self::todo(),
        }];
        foreach ([
            ['todos_list', self::ZONE + ['done' => false, 'limit' => 10]], ['todos_get', ['todo' => self::ONE]], ['todos_create', ['title' => 'x', 'parent' => self::ONE]],
            ['todos_update', ['todo' => self::ONE, 'due' => null, 'version' => self::V1]], ['todos_update', ['todo' => self::ONE, 'title' => 'x']],
            ['todos_complete', ['todo' => self::ONE]], ['todos_reopen', ['todo' => self::ONE]], ['todos_delete', ['todo' => self::ONE, 'subtasks' => 'destroy']],
            ['todo_tags_list', self::ZONE], ['todo_comments_list', ['since' => '2026-12-13T10:00:00Z']], ['todo_comments_create', ['todo' => self::ONE, 'text' => 'x']],
            ['todo_comments_update', ['comment' => self::COMMENT, 'text' => 'y']], ['todo_comments_delete', ['comment' => self::COMMENT]],
        ] as [$name, $arguments]) {
            $done = $call($name, $arguments);
            self::assertFalse($done['isError'] ?? false, $name . (json_encode($done) ?: ''));
        }
        $sent = array_column($this->mail->calls, 1, 0);
        self::assertFalse($sent['todos/list']['done']);
        self::assertSame('destroy', $sent['todos/delete']['subtasks']);
        self::assertSame(['kind' => 'key', 'id' => $key['id'], 'name' => 'Nexus'], $sent['todo-comments/create']['author']);
        $updates = array_values(array_filter($this->mail->calls, static fn (array $c): bool => $c[0] === 'todos/update'));
        self::assertSame([null, self::V1], [$updates[0][1]['due'], $updates[0][1]['version']]);
        self::assertArrayHasKey('due', $updates[0][1]);
        self::assertArrayNotHasKey('due', $updates[1][1]);
        self::assertTrue($call('todos_list', [])['isError'] ?? false, 'the time zone is required');

        $reader = $this->key($tenant, [Scope::TODOS_READ], 'Reader')['actor'];
        $refused = $this->services->mcpServer()->handle(['jsonrpc' => '2.0', 'id' => 1, 'method' => 'tools/call', 'params' => ['name' => 'todos_create', 'arguments' => $at + ['title' => 'x']]], $reader);
        self::assertSame([true, 'missing_scope'], [$refused['result']['isError'], $refused['result']['structuredContent']['code']]);
    }

    /** The calls this service makes are calls mk-mail has (mailserver/internal/pim/todos.go), and the fake's are the real client's. */
    public function testTheCallsAreMkMails(): void
    {
        $go = (string) file_get_contents(dirname(__DIR__, 2) . '/mailserver/internal/pim/todos.go');
        preg_match_all('~"/internal/v1/((?:todos|todo-comments)/[a-z]+)":~', $go, $m);
        $calls = array_values(array_filter(MailboxData::CALLS, static fn (string $c): bool => str_starts_with($c, 'todo')));
        sort($calls);
        sort($m[1]);
        self::assertCount(12, $calls);
        self::assertSame($m[1], $calls);
        self::assertTrue(is_a(CurlMailboxData::class, MailboxData::class, true));
        self::assertSame(1, preg_match(TodoService::TODO_ID, self::SUBTASK));
    }

    /** @return array{0: Tenant, 1: string, 2: string} a tenant, its mailbox and the mailbox's path */
    private function place(): array
    {
        $tenant = $this->tenant('Acme');
        $directory = $this->services->mailDirectory();
        $directory->addDomain($tenant, 'lists.example', Actor::system());
        $directory->addMailbox($tenant, 'inbox@lists.example', 'mailkern-mailbox-password', Actor::system());
        $mailbox = (string) $this->db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['inbox@lists.example']);
        return [$tenant, $mailbox, "/v1/tenants/{$tenant->publicId}/mailboxes/$mailbox"];
    }

    private function audits(): int
    {
        return (int) $this->db->value("SELECT COUNT(*) FROM audit_events WHERE action LIKE 'mailbox.todo%'");
    }

    /** @return array<string, mixed> the detail of the one record of the action, which is on the mailbox */
    private function audit(string $action, string $mailbox): array
    {
        $rows = $this->db->rows('SELECT target_type, target_public_id, detail FROM audit_events WHERE action = ?', [$action]);
        self::assertCount(1, $rows, $action);
        self::assertSame(['mailbox', $mailbox], [$rows[0]['target_type'], $rows[0]['target_public_id']]);
        return json_decode((string) $rows[0]['detail'], true);
    }
}
