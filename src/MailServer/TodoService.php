<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Time;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;

/**
 * A mailbox's todos and the comments on them (#1081, slice T2 of docs/TODOS.md): read from mk-mail with todos:read,
 * changed with todos:write. Both scopes are the owners' (the rule of calendars:read for personal content), and a key
 * holds them only when named. mk-mail keeps the todos and checks the fields; what is decided here is who may ask, who
 * the author of a comment is (from the login, never from the request), and that a shared mailbox has no todos.
 *
 * Every write is in the audit log on the mailbox with the ids and, for an update, the names of the fields changed:
 * never a title, a description, a tag or a comment's text. A change of a todo that left it as it was is not recorded.
 *
 * @phpstan-type Opened array{tenant: Tenant, mailbox: array{id: int, public_id: string, address: string, store_id: string, tenant_store_id: string, deleted_at: ?string, kind: string}}
 * @phpstan-type Problem array{pointer: string, code: string, message: string}
 */
final class TodoService
{
    /** mk-mail's ids of a todo and of a comment: the JMAP ids. */
    public const string TODO_ID = '/^ev[0-9a-f]{32}$/D';
    public const string COMMENT_ID = '/^tc[0-9a-f]{32}$/D';

    public const array VIEWS = ['open', 'today', 'overdue', 'tomorrow', 'coming', 'no_deadline', 'done'];
    public const array PRIORITIES = ['high', 'medium', 'low', 'none'];
    public const array FIELDS = ['title', 'description', 'priority', 'due', 'tags', 'parent'];

    public const int MAX_PAGE = 200;
    public const int DEFAULT_PAGE = 50;
    public const int MAX_QUERY = 200;
    /** In bytes of UTF-8, as mk-mail counts them. */
    public const int MAX_TITLE = 1024;
    public const int MAX_DESCRIPTION = 65536;
    public const int MAX_COMMENT = 16384;
    /** The longest name of an author that mk-mail takes, in bytes. */
    private const int MAX_AUTHOR_NAME = 320;

    public function __construct(private readonly MailboxDataAccess $access, private readonly AuditLog $audit)
    {
    }

    /**
     * A page of the mailbox's todos, in the order of the views.
     *
     * @param array<string, mixed> $query time_zone (required), view, tag, parent, done, q, limit, cursor
     * @return array{data: list<array<string, mixed>>, total: int, next_cursor: ?string}
     */
    public function todos(Actor $actor, string $tenant, string $mailbox, array $query): array
    {
        $o = $this->open($actor, $tenant, $mailbox, Scope::TODOS_READ);
        $errors = [];
        $call = ['time_zone' => self::zone($query, $errors)] + self::page($query, $errors);
        $view = self::text($query, 'view', 20, $errors);
        if ($view !== null && !in_array($view, self::VIEWS, true)) {
            $errors[] = ['pointer' => '/view', 'code' => 'enum', 'message' => 'view is one of: ' . implode(', ', self::VIEWS) . '.'];
        }
        $parent = self::text($query, 'parent', 64, $errors);
        if ($parent !== null && preg_match(self::TODO_ID, $parent) !== 1) {
            $errors[] = ['pointer' => '/parent', 'code' => 'format', 'message' => 'parent is the id of a todo.'];
        }
        $done = $query['done'] ?? null; // a boolean over MCP, a text over HTTP
        if (!in_array($done, [null, '', true, false, 'true', 'false'], true)) {
            $errors[] = ['pointer' => '/done', 'code' => 'type', 'message' => 'done is true or false.'];
        }
        $call += array_filter([
            'view' => $view,
            'tag' => self::text($query, 'tag', 1000, $errors),
            'parent' => $parent,
            'done' => $done === null || $done === '' ? null : $done === true || $done === 'true',
            'q' => self::text($query, 'q', self::MAX_QUERY, $errors),
        ], static fn (mixed $v): bool => $v !== null);
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        $body = $this->ask('todos/list', $o, $call);
        $data = [];
        foreach (is_array($body['todos'] ?? null) ? $body['todos'] : [] as $t) {
            if (is_array($t) && is_string($t['id'] ?? null) && preg_match(self::TODO_ID, $t['id']) === 1) {
                $data[] = ['object' => 'todo_summary'] + self::shared($t, $o['mailbox']['public_id']) + [
                    'has_description' => ($t['has_description'] ?? false) === true,
                    'overdue' => ($t['overdue'] ?? false) === true,
                ];
            }
        }
        return self::listed($data, $body, $call['offset']);
    }

    /** @return array<string, mixed> */
    public function todo(Actor $actor, string $tenant, string $mailbox, string $todo): array
    {
        $o = $this->open($actor, $tenant, $mailbox, Scope::TODOS_READ);
        self::id(self::TODO_ID, $todo, 'todo');
        return self::todoToApi($this->ask('todos/get', $o, ['todo' => $todo]), $o['mailbox']['public_id']);
    }

    /**
     * @param array<string, mixed> $body title, description, priority, due, tags, parent
     * @return array<string, mixed>
     */
    public function create(Actor $actor, string $tenant, string $mailbox, array $body): array
    {
        $o = $this->open($actor, $tenant, $mailbox, Scope::TODOS_WRITE);
        $made = self::todoToApi($this->ask('todos/create', $o, ['address' => $o['mailbox']['address']] + self::fields($body)), $o['mailbox']['public_id']);
        $this->record($actor, $o, 'todo_created', ['todo_id' => $made['id']], 'todos.create');
        return $made;
    }

    /**
     * Changes the fields given. With version, the todo's as it was read, the change is refused when the todo changed
     * since (409 changed).
     *
     * @param array<string, mixed> $body any of title, description, priority, due, tags and parent, and version
     * @return array<string, mixed>
     */
    public function update(Actor $actor, string $tenant, string $mailbox, string $todo, array $body): array
    {
        $o = $this->open($actor, $tenant, $mailbox, Scope::TODOS_WRITE);
        self::id(self::TODO_ID, $todo, 'todo');
        $fields = self::fields($body);
        if (array_key_exists('version', $body)) {
            if (!is_string($body['version']) || preg_match('/^[0-9a-f]{1,64}$/D', $body['version']) !== 1) {
                throw Failure::field('/version', 'format', 'version is the todo\'s version as the API gave it.');
            }
            $fields['version'] = $body['version'];
        }
        return $this->change($actor, $o, $todo, 'todos/update', $fields, 'todo_updated', 'todos.update');
    }

    /**
     * @param array<string, mixed> $body subtasks: complete or leave, what becomes of the open ones
     * @return array<string, mixed>
     */
    public function complete(Actor $actor, string $tenant, string $mailbox, string $todo, array $body): array
    {
        $o = $this->open($actor, $tenant, $mailbox, Scope::TODOS_WRITE);
        self::id(self::TODO_ID, $todo, 'todo');
        return $this->change($actor, $o, $todo, 'todos/complete', self::subtasks($body, ['complete', 'leave']), 'todo_completed', 'todos.complete');
    }

    /** @return array<string, mixed> */
    public function reopen(Actor $actor, string $tenant, string $mailbox, string $todo): array
    {
        $o = $this->open($actor, $tenant, $mailbox, Scope::TODOS_WRITE);
        self::id(self::TODO_ID, $todo, 'todo');
        return $this->change($actor, $o, $todo, 'todos/reopen', [], 'todo_reopened', 'todos.reopen');
    }

    /** @param array<string, mixed> $query subtasks: destroy or leave, what becomes of them */
    public function delete(Actor $actor, string $tenant, string $mailbox, string $todo, array $query): void
    {
        $o = $this->open($actor, $tenant, $mailbox, Scope::TODOS_WRITE);
        self::id(self::TODO_ID, $todo, 'todo');
        $mode = self::subtasks($query, ['destroy', 'leave']);
        $this->ask('todos/delete', $o, ['address' => $o['mailbox']['address'], 'todo' => $todo] + $mode);
        $this->record($actor, $o, 'todo_deleted', ['todo_id' => $todo] + $mode, 'todos.delete');
    }

    /**
     * The counts of the views, over all todos and for each tag.
     *
     * @param array<string, mixed> $query time_zone (required)
     * @return array{all: array<string, int>, data: list<array<string, int|string>>, next_cursor: null}
     */
    public function tags(Actor $actor, string $tenant, string $mailbox, array $query): array
    {
        $o = $this->open($actor, $tenant, $mailbox, Scope::TODOS_READ);
        $errors = [];
        $zone = self::zone($query, $errors);
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        $body = $this->ask('todos/tags', $o, ['time_zone' => $zone]);
        $data = [];
        foreach (is_array($body['tags'] ?? null) ? $body['tags'] : [] as $t) {
            if (is_array($t) && is_string($t['tag'] ?? null)) {
                $data[] = ['tag' => $t['tag']] + self::counts($t);
            }
        }
        return ['all' => self::counts(is_array($body['all'] ?? null) ? $body['all'] : []), 'data' => $data, 'next_cursor' => null];
    }

    /**
     * The comments of one todo, or of all. With since, those made or edited at or after that moment, the oldest
     * change first.
     *
     * @param array<string, mixed> $query todo, since, limit, cursor
     * @return array{data: list<array<string, mixed>>, total: int, next_cursor: ?string}
     */
    public function comments(Actor $actor, string $tenant, string $mailbox, array $query): array
    {
        $o = $this->open($actor, $tenant, $mailbox, Scope::TODOS_READ);
        $errors = [];
        $call = ['author' => self::author($actor, $o['tenant']->id)] + self::page($query, $errors);
        $todo = self::text($query, 'todo', 64, $errors);
        if ($todo !== null) {
            if (preg_match(self::TODO_ID, $todo) !== 1) {
                $errors[] = ['pointer' => '/todo', 'code' => 'format', 'message' => 'todo is the id of a todo.'];
            }
            $call['todo'] = $todo;
        }
        $since = self::text($query, 'since', 40, $errors);
        if ($since !== null) {
            $at = Time::fromApi($since);
            if ($at === null || preg_match('/^(?:19[7-9]|[2-9]\d\d)\d-/', $at) !== 1) {
                $errors[] = ['pointer' => '/since', 'code' => 'format', 'message' => 'since is an RFC 3339 time, such as 2026-12-14T09:30:00Z.'];
            } else {
                $call['since'] = str_replace(' ', 'T', $at) . 'Z';
            }
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        $body = $this->ask('todo-comments/list', $o, $call);
        $data = [];
        foreach (is_array($body['comments'] ?? null) ? $body['comments'] : [] as $c) {
            if (is_array($c)) {
                $data[] = self::commentToApi($c);
            }
        }
        return self::listed($data, $body, $call['offset']);
    }

    /**
     * @param array<string, mixed> $body todo and text
     * @return array<string, mixed>
     */
    public function addComment(Actor $actor, string $tenant, string $mailbox, array $body): array
    {
        $o = $this->open($actor, $tenant, $mailbox, Scope::TODOS_WRITE);
        $todo = is_string($body['todo'] ?? null) ? $body['todo'] : '';
        self::id(self::TODO_ID, $todo, 'todo');
        $made = self::commentToApi($this->ask('todo-comments/create', $o, ['todo' => $todo, 'text' => self::commentText($body), 'author' => self::author($actor, $o['tenant']->id)]));
        $this->record($actor, $o, 'todo_comment_created', ['todo_id' => $made['todo'], 'comment_id' => $made['id']], 'todo_comments.create');
        return $made;
    }

    /**
     * @param array<string, mixed> $body text
     * @return array<string, mixed>
     */
    public function editComment(Actor $actor, string $tenant, string $mailbox, string $comment, array $body): array
    {
        $o = $this->open($actor, $tenant, $mailbox, Scope::TODOS_WRITE);
        self::id(self::COMMENT_ID, $comment, 'comment');
        $now = self::commentToApi($this->ask('todo-comments/update', $o, ['comment' => $comment, 'text' => self::commentText($body), 'author' => self::author($actor, $o['tenant']->id)], 'comment'));
        $this->record($actor, $o, 'todo_comment_updated', ['todo_id' => $now['todo'], 'comment_id' => $now['id']], 'todo_comments.update');
        return $now;
    }

    public function deleteComment(Actor $actor, string $tenant, string $mailbox, string $comment): void
    {
        $o = $this->open($actor, $tenant, $mailbox, Scope::TODOS_WRITE);
        self::id(self::COMMENT_ID, $comment, 'comment');
        $was = self::commentToApi($this->ask('todo-comments/delete', $o, ['comment' => $comment, 'author' => self::author($actor, $o['tenant']->id)], 'comment'));
        $this->record($actor, $o, 'todo_comment_deleted', ['todo_id' => $was['todo'], 'comment_id' => $was['id']], 'todo_comments.delete');
    }

    /**
     * Who writes a comment, from the login. The id decides who may change it later, so an operator viewing as a user
     * (#334) writes as the operator: what they write is not the user's, and the user's comments stay the user's. The
     * name is a key's own, or a person's as the audit trail shows it; as there, a managing tenant's key or person is
     * not named in a child tenant.
     *
     * @return array{kind: string, id: string, name: string}
     */
    private static function author(Actor $actor, int $tenantId): array
    {
        $name = $actor->tenantId === $tenantId && $actor->keyName !== null ? $actor->keyName : $actor->labelIn($tenantId);
        $name = (string) preg_replace('/[\x00-\x1F\x7F]+/', ' ', $name);
        return [
            'kind' => $actor->isApiKey() ? 'key' : 'person',
            'id' => $actor->viewAs['operator_public_id'] ?? $actor->publicId,
            'name' => mb_strcut($name, 0, self::MAX_AUTHOR_NAME, 'UTF-8'),
        ];
    }

    /**
     * The tenant and the mailbox, for the scope. A shared mailbox has no todos, and a deleted one takes no write.
     *
     * @return Opened
     */
    private function open(Actor $actor, string $tenant, string $mailbox, string $scope): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, $scope);
        if ($o['mailbox']['kind'] === 'shared') {
            throw Failure::conflict('shared_mailbox', 'A shared mailbox has no todos: they belong to a person\'s own mailbox.');
        }
        if ($scope === Scope::TODOS_WRITE && $o['mailbox']['deleted_at'] !== null) {
            throw Failure::conflict('mailbox_deleted', 'The mailbox is deleted. Restore it before changing its todos.');
        }
        return $o;
    }

    /**
     * Changes one todo, and records it when it changed. mk-mail writes nothing when every field has its value already,
     * so the version before and after tells.
     *
     * @param Opened $o
     * @param value-of<MailboxData::CALLS> $call
     * @param array<string, mixed> $fields
     * @return array<string, mixed>
     */
    private function change(Actor $actor, array $o, string $todo, string $call, array $fields, string $action, string $via): array
    {
        $before = self::todoToApi($this->ask('todos/get', $o, ['todo' => $todo]), $o['mailbox']['public_id']);
        $after = self::todoToApi($this->ask($call, $o, ['address' => $o['mailbox']['address'], 'todo' => $todo] + $fields), $o['mailbox']['public_id']);
        if ($after['version'] !== $before['version']) {
            $detail = ['todo_id' => $todo];
            if ($action === 'todo_updated') {
                $detail['fields'] = array_values(array_filter(self::FIELDS, static fn (string $f): bool => array_key_exists($f, $fields) && $before[$f] !== $after[$f]));
            } elseif (isset($fields['subtasks'])) {
                $detail['subtasks'] = $fields['subtasks'];
            }
            $this->record($actor, $o, $action, $detail, $via);
        }
        return $after;
    }

    /**
     * @param Opened $o
     * @param array<string, mixed> $detail ids, the names of fields and the subtasks mode: never content
     */
    private function record(Actor $actor, array $o, string $action, array $detail, string $via): void
    {
        $this->audit->record($actor, $o['tenant']->id, 'mailbox.' . $action, 'mailbox', $o['mailbox']['public_id'], $detail + ['via' => $via]);
    }

    /**
     * Asks mk-mail and returns its answer, or throws what it refused. $what is what a 404 is about.
     *
     * @param value-of<MailboxData::CALLS> $call
     * @param Opened $o
     * @param array<string, mixed> $extra
     * @return array<string, mixed>
     */
    private function ask(string $call, array $o, array $extra, string $what = 'todo'): array
    {
        $answer = $this->access->ask($call, $o['mailbox'], $extra);
        if ($answer['status'] === 200) {
            return $answer['body'];
        }
        $code = is_string($answer['body']['error'] ?? null) ? $answer['body']['error'] : '';
        throw match (true) {
            $answer['status'] === 404 => Failure::notFound($what),
            $code === 'invalid_field' => self::invalid($answer['body']),
            $code === 'not_the_author' => Failure::forbidden('not_the_author', 'Only its author may change or delete a comment.'),
            $code === 'changed' => Failure::conflict('changed', 'The todo changed since it was read. Read it again and make the change then.'),
            $code === 'recurring' => Failure::conflict('recurring', 'A recurring todo is not changed here. Change it in the program that made it.'),
            $code === 'open_subtasks' => Failure::conflict('open_subtasks', 'The todo has open subtasks. Say what becomes of them with subtasks: complete (complete them too) or leave (leave them open).'),
            $code === 'has_subtasks' => Failure::conflict('has_subtasks', 'The todo has subtasks. Say what becomes of them with subtasks: destroy (delete them too) or leave (each becomes a todo without a parent).'),
            $code === 'limit_reached' => Failure::conflict('limit_reached', 'A limit is reached: the mailbox\'s todos, the todo\'s subtasks or comments, or the room for calendars.'),
            $code === 'refused' => Failure::conflict('refused', 'The calendar storage does not take the todo as another program left it. Change it in that program.'),
            default => Failure::unavailable('mail_server_error', 'The mail server could not do this now. Try again later.'),
        };
    }

    /** @param array<string, mixed> $body mk-mail's answer: the field, and whether it is too long */
    private static function invalid(array $body): Failure
    {
        $field = is_string($body['field'] ?? null) ? $body['field'] : '';
        if (($body['too_long'] ?? false) === true) {
            return Failure::field('/' . $field, 'max_length', $field === 'tags' ? 'A todo has at most 50 tags, each of at most 255 bytes.' : "$field is too long.");
        }
        return Failure::field('/' . $field, 'format', match ($field) {
            'title' => 'title is one line of text, not blank and without control characters.',
            'description' => 'description is plain text; its only control characters are line breaks and tabs.',
            'priority' => 'priority is one of: ' . implode(', ', self::PRIORITIES) . '.',
            'due' => 'due is a date such as 2026-12-14, a UTC time with whole seconds such as 2026-12-14T14:00:00Z, or null.',
            'tags' => 'tags is a list of texts without control characters.',
            'parent' => 'parent is the id of a todo of this mailbox that is not a subtask itself; a todo that has subtasks cannot become one.',
            'time_zone' => 'time_zone is an IANA time zone, such as Europe/Copenhagen.',
            'text' => 'text is plain text that is not blank; its only control characters are line breaks and tabs.',
            default => 'A field is not valid.',
        });
    }

    /**
     * The fields of a todo that a body gives. mk-mail checks the values; here only what it would not read as a
     * request at all is refused, so the caller is told which field it is.
     *
     * @param array<string, mixed> $body
     * @return array<string, mixed>
     */
    private static function fields(array $body): array
    {
        $fields = array_intersect_key($body, array_flip(self::FIELDS));
        $errors = [];
        foreach (['title' => self::MAX_TITLE, 'description' => self::MAX_DESCRIPTION] as $name => $max) {
            if (is_string($fields[$name] ?? null) && strlen($fields[$name]) > $max) {
                $errors[] = ['pointer' => '/' . $name, 'code' => 'max_length', 'message' => "$name is at most $max bytes of UTF-8."];
            }
        }
        $parent = $fields['parent'] ?? null;
        if ($parent !== null && (!is_string($parent) || preg_match(self::TODO_ID, $parent) !== 1)) {
            $errors[] = ['pointer' => '/parent', 'code' => 'format', 'message' => 'parent is the id of a todo, or null.'];
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        return $fields;
    }

    /**
     * @param array<string, mixed> $given
     * @param list<string> $modes
     * @return array{subtasks?: string}
     */
    private static function subtasks(array $given, array $modes): array
    {
        $mode = $given['subtasks'] ?? null;
        if ($mode === null || $mode === '') {
            return [];
        }
        if (!is_string($mode) || !in_array($mode, $modes, true)) {
            throw Failure::field('/subtasks', 'enum', 'subtasks is one of: ' . implode(', ', $modes) . '.');
        }
        return ['subtasks' => $mode];
    }

    /** @param array<string, mixed> $body */
    private static function commentText(array $body): string
    {
        $text = is_string($body['text'] ?? null) ? $body['text'] : '';
        if (strlen($text) > self::MAX_COMMENT) {
            throw Failure::field('/text', 'max_length', 'text is at most ' . self::MAX_COMMENT . ' bytes of UTF-8.');
        }
        return $text;
    }

    private static function id(string $pattern, string $id, string $what): void
    {
        if (preg_match($pattern, $id) !== 1) {
            throw Failure::notFound($what);
        }
    }

    /**
     * A text of the query, or null when it is missing or empty.
     *
     * @param array<string, mixed> $query
     * @param list<Problem> $errors
     */
    private static function text(array $query, string $name, int $max, array &$errors): ?string
    {
        $v = $query[$name] ?? null;
        if ($v === null || $v === '') {
            return null;
        }
        if (!is_string($v) || !mb_check_encoding($v, 'UTF-8') || mb_strlen($v) > $max) {
            $errors[] = ['pointer' => '/' . $name, 'code' => 'format', 'message' => "$name is a text of at most $max characters."];
            return null;
        }
        return $v;
    }

    /**
     * The person's time zone, which says when today is: there is no default. mk-mail knows the zones.
     *
     * @param array<string, mixed> $query
     * @param list<Problem> $errors
     */
    private static function zone(array $query, array &$errors): string
    {
        $zone = $query['time_zone'] ?? null;
        if (!is_string($zone) || preg_match('~^[A-Za-z0-9_+/-]{1,64}$~D', $zone) !== 1) {
            $errors[] = $zone === null || $zone === ''
                ? ['pointer' => '/time_zone', 'code' => 'required', 'message' => 'time_zone is required: the person\'s IANA time zone, such as Europe/Copenhagen. It says when today is.']
                : ['pointer' => '/time_zone', 'code' => 'format', 'message' => 'time_zone is an IANA time zone, such as Europe/Copenhagen.'];
            return '';
        }
        return $zone;
    }

    /**
     * @param array<string, mixed> $query
     * @param list<Problem> $errors
     * @return array{offset: int, limit: int}
     */
    private static function page(array $query, array &$errors): array
    {
        $raw = $query['limit'] ?? self::DEFAULT_PAGE;
        $limit = is_int($raw) || (is_string($raw) && preg_match('/^\d{1,3}$/D', $raw) === 1) ? (int) $raw : 0;
        if ($limit < 1 || $limit > self::MAX_PAGE) {
            $errors[] = ['pointer' => '/limit', 'code' => 'range', 'message' => 'limit is a whole number from 1 to ' . self::MAX_PAGE . '.'];
        }
        $cursor = $query['cursor'] ?? null;
        $offset = 0;
        if ($cursor !== null && $cursor !== '') {
            if (!is_string($cursor) || preg_match('/^o([0-9]{1,8})$/D', $cursor, $m) !== 1) {
                $errors[] = ['pointer' => '/cursor', 'code' => 'format', 'message' => 'The cursor is not one this API returned.'];
            } else {
                $offset = (int) $m[1];
            }
        }
        return ['offset' => $offset, 'limit' => $limit];
    }

    /**
     * @param list<array<string, mixed>> $data
     * @param array<string, mixed> $body
     * @return array{data: list<array<string, mixed>>, total: int, next_cursor: ?string}
     */
    private static function listed(array $data, array $body, int $offset): array
    {
        return [
            'data' => $data,
            'total' => is_int($body['total'] ?? null) ? $body['total'] : count($data),
            'next_cursor' => is_int($body['next'] ?? null) && $body['next'] > $offset ? 'o' . $body['next'] : null,
        ];
    }

    /**
     * @param array<array-key, mixed> $t
     * @return array<string, mixed>
     */
    private static function todoToApi(array $t, string $mailboxId): array
    {
        if (!is_string($t['id'] ?? null) || preg_match(self::TODO_ID, $t['id']) !== 1) {
            throw Failure::unavailable('mail_server_error', 'The mail server did not answer with the todo.');
        }
        return ['object' => 'todo'] + self::shared($t, $mailboxId) + ['description' => is_string($t['description'] ?? null) ? $t['description'] : ''];
    }

    /**
     * The fields a todo and its summary share. Texts are given whole: another program may have written longer ones.
     *
     * @param array<array-key, mixed> $t
     * @return array<string, mixed>
     */
    private static function shared(array $t, string $mailboxId): array
    {
        $text = static fn (string $k): ?string => is_string($t[$k] ?? null) && $t[$k] !== '' ? $t[$k] : null;
        $count = static fn (string $k): int => is_int($t[$k] ?? null) ? max(0, $t[$k]) : 0;
        return [
            'id' => $t['id'],
            'mailbox_id' => $mailboxId,
            'uid' => $text('uid') ?? '',
            'title' => $text('title') ?? '',
            'priority' => in_array($t['priority'] ?? null, self::PRIORITIES, true) ? $t['priority'] : 'none',
            'due' => $text('due'),
            'tags' => array_values(array_filter(is_array($t['tags'] ?? null) ? $t['tags'] : [], is_string(...))),
            'parent' => $text('parent'),
            'done' => ($t['done'] ?? false) === true,
            'completed_at' => $text('completed_at'),
            'created_at' => $text('created_at'),
            'updated_at' => $text('updated_at'),
            'recurring' => ($t['recurring'] ?? false) === true,
            'subtask_count' => $count('subtask_count'),
            'open_subtask_count' => $count('open_subtask_count'),
            'comment_count' => $count('comment_count'),
            'last_comment_at' => $text('last_comment_at'),
            'version' => $text('version') ?? '',
        ];
    }

    /**
     * @param array<array-key, mixed> $c
     * @return array<string, mixed>
     */
    private static function commentToApi(array $c): array
    {
        $author = $c['author'] ?? null;
        if (!is_string($c['id'] ?? null) || preg_match(self::COMMENT_ID, $c['id']) !== 1 || !is_array($author)) {
            throw Failure::unavailable('mail_server_error', 'The mail server did not answer with the comment.');
        }
        $text = static fn (mixed $v): string => is_string($v) ? $v : '';
        return [
            'object' => 'todo_comment',
            'id' => $c['id'],
            'todo' => $text($c['todo'] ?? null),
            'author' => [
                'kind' => ($author['kind'] ?? null) === 'key' ? 'key' : 'person',
                'id' => $text($author['id'] ?? null),
                'name' => $text($author['name'] ?? null),
            ],
            'mine' => ($c['mine'] ?? false) === true,
            'created_at' => $text($c['created_at'] ?? null),
            'edited_at' => is_string($c['edited_at'] ?? null) ? $c['edited_at'] : null,
            'text' => $text($c['text'] ?? null),
        ];
    }

    /**
     * @param array<array-key, mixed> $counts
     * @return array<string, int>
     */
    private static function counts(array $counts): array
    {
        $out = [];
        foreach (self::VIEWS as $view) {
            $out[$view] = is_int($counts[$view] ?? null) ? max(0, $counts[$view]) : 0;
        }
        return $out;
    }
}
