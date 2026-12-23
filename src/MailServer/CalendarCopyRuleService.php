<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\Kernel\Time;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;

/**
 * Copy rules between two calendars of one mailbox (work item #1144, slice S2 of the plan "own calendars with a sync
 * rule between them"). mk-mail's engine (S1, mailserver/internal/caldav/copyrule.go) copies the events of one
 * calendar into the other; this service keeps the rules, in calendar_copy_rules, and hands each active one to mk-mail.
 *
 * - Nothing syncs unless a rule says so (decision 1). A rule is between two calendars of the same mailbox that take
 *   events, as calendars.list gives them: a calendar the mailbox does not have (another mailbox's, or none) is 422
 *   not_found, so a rule never reaches across mailboxes. One rule per pair, whichever way round (409 already_exists),
 *   at most MAX_RULES a mailbox (409 limit_reached). The calendars of a rule never change: another pair is another rule.
 * - direction a_to_b, b_to_a or both; detail busy (the default) or whole (decision 3); all_day whether all-day events
 *   marked busy are copied (decision 4, default true). A new rule is one way, busy only.
 * - state active or paused. mk-mail runs an active rule right after it is made or changed, and every 5 minutes
 *   (CalendarCopyRuleRunTask); a paused rule is not run, and its copies stay as they were. Removing a rule has mk-mail
 *   remove its copies first: when mk-mail cannot, the rule stays (503) and nothing changed.
 * - A rule never changes a calendar's includeInAvailability (the owner's answer to question 2375): that stays the
 *   person's own setting, and the copies, marked busy, count wherever their calendar counts.
 * - The audit has each rule made, changed, paused, resumed or removed, with the two calendars' names and the
 *   direction, never an event (decision 11).
 *
 * The API and MCP reach it with calendars:read and calendars:write, the owners' (CalendarService's rule for personal
 * content); the webmail over JMAP as the signed-in mailbox (CalendarCopyRuleJmap), its own rules only.
 */
final class CalendarCopyRuleService
{
    public const string PREFIX = 'ccr';
    public const int MAX_RULES = 20;
    public const array DIRECTIONS = ['a_to_b', 'b_to_a', 'both'];
    public const array DETAILS = ['busy', 'whole'];
    public const string ACTIVE = 'active';
    public const string PAUSED = 'paused';
    /** How often the task runs every active rule, and how many rules one round runs at most. */
    public const int RUN_EVERY_SECONDS = 300;
    public const int RUN_BATCH = 500;
    /** The engine's direction names, as mk-mail takes them. */
    private const array ENGINE_DIRECTION = ['a_to_b' => 'a-to-b', 'b_to_a' => 'b-to-a', 'both' => 'both'];
    private const array COUNTS = ['created', 'updated', 'removed', 'unchanged', 'skipped'];

    private const string COLUMNS = 'r.id, r.public_id, r.tenant_id, r.mailbox_id, r.store_id, r.calendar_a, r.calendar_b, r.direction, r.detail,'
        . ' r.all_day, r.state, r.last_run_at, r.last_run_counts, r.last_run_error, r.version, r.created_at, r.updated_at,'
        . ' m.public_id AS mailbox_public_id, m.address, m.store_id AS mailbox_store_id, m.deleted_at, t.mail_store_id AS tenant_store_id'
        . ' FROM calendar_copy_rules r JOIN mailboxes m ON m.id = r.mailbox_id JOIN tenants t ON t.id = r.tenant_id';

    public function __construct(
        private readonly Connection $db,
        private readonly MailboxDataAccess $access,
        private readonly AuditLog $audit,
        private readonly Clock $clock,
    ) {
    }

    /** @return list<array<string, mixed>> the mailbox's rules, oldest first, as the API shows them */
    public function list(Actor $actor, string $tenant, string $mailbox): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::CALENDARS_READ);
        return array_map(self::toApi(...), $this->rows($o['mailbox']['id']));
    }

    /** @return array<string, mixed> */
    public function get(Actor $actor, string $tenant, string $mailbox, string $rule): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::CALENDARS_READ);
        return self::toApi($this->find($o['mailbox']['id'], $rule) ?? throw Failure::notFound('calendar_copy_rule'));
    }

    /** @return array<string, mixed> */
    public function create(Actor $actor, string $tenant, string $mailbox, mixed $body): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::CALENDARS_WRITE);
        return $this->createIn($actor, $o['tenant']->id, $o['mailbox'], $body);
    }

    /** @return array<string, mixed> */
    public function update(Actor $actor, string $tenant, string $mailbox, string $rule, ?int $version, mixed $body): array
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::CALENDARS_WRITE);
        if ($version === null) {
            throw Failure::preconditionRequired('version_required', 'Send the version you edited (If-Match header with the ETag) so a concurrent change is not overwritten.');
        }
        return $this->updateIn($actor, $o['tenant']->id, $o['mailbox'], $rule, $version, $body);
    }

    public function delete(Actor $actor, string $tenant, string $mailbox, string $rule): void
    {
        $o = $this->access->open($actor, $tenant, $mailbox, Scope::CALENDARS_WRITE);
        $this->deleteIn($actor, $o['tenant']->id, $o['mailbox'], $rule);
    }

    // The signed-in mailbox's own rules, for JMAP (CalendarCopyRuleJmap).

    /** @return list<array<string, mixed>> */
    public function listAsOwner(Actor $owner): array
    {
        return array_map(self::toApi(...), $this->rows($this->own($owner)['id']));
    }

    /** @return array<string, mixed> */
    public function createAsOwner(Actor $owner, mixed $body): array
    {
        return $this->createIn($owner, (int) $owner->tenantId, $this->own($owner), $body);
    }

    /** @return array<string, mixed> the update with the version the rule has now, as a JMAP update names none */
    public function updateAsOwner(Actor $owner, string $rule, mixed $body): array
    {
        $mailbox = $this->own($owner);
        $found = $this->find($mailbox['id'], $rule) ?? throw Failure::notFound('calendar_copy_rule');
        return $this->updateIn($owner, (int) $owner->tenantId, $mailbox, $rule, (int) $found['version'], $body);
    }

    public function deleteAsOwner(Actor $owner, string $rule): void
    {
        $this->deleteIn($owner, (int) $owner->tenantId, $this->own($owner), $rule);
    }

    /**
     * One round of the 5-minute run: the active rules of live mailboxes, those run longest ago first, each handed to
     * mk-mail; what it did is kept on the rule. A rule that fails keeps its reason and is tried again next round.
     *
     * @return array{run: int, failed: int}
     */
    public function runDue(): array
    {
        $rows = $this->db->rows('SELECT ' . self::COLUMNS . ' WHERE r.state = ? AND m.deleted_at IS NULL AND m.state = ? AND t.deleted_at IS NULL AND t.status = ?'
            . ' ORDER BY r.last_run_at IS NOT NULL, r.last_run_at, r.id LIMIT ' . self::RUN_BATCH, [self::ACTIVE, 'active', 'active']);
        $run = 0;
        $failed = 0;
        foreach ($rows as $row) {
            $this->runNow($row) ? $run++ : $failed++;
        }
        return ['run' => $run, 'failed' => $failed];
    }

    /**
     * @param array{id: int, public_id: string, address: string, store_id: string, tenant_store_id: string, deleted_at: ?string, kind: string} $mailbox
     * @return array<string, mixed>
     */
    private function createIn(Actor $actor, int $tenantId, array $mailbox, mixed $body): array
    {
        $in = self::input($body, true);
        $this->refuseIfNotWritable($mailbox);
        $names = $this->calendars($mailbox);
        $errors = [];
        foreach (['calendar_a', 'calendar_b'] as $k) {
            if (!isset($names[$in[$k]])) {
                $errors[] = ['pointer' => "/$k", 'code' => 'not_found', 'message' => "This mailbox has no calendar with events of that id; $k is an id from calendars.list of the same mailbox."];
            }
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        $pair = self::pairKey($in['calendar_a'], $in['calendar_b']);
        $id = $this->db->transaction(function () use ($actor, $tenantId, $mailbox, $in, $pair, $names): int {
            $this->db->row('SELECT id FROM mailboxes WHERE id = ? FOR UPDATE', [$mailbox['id']]);
            if ((int) $this->db->value('SELECT COUNT(*) FROM calendar_copy_rules WHERE mailbox_id = ?', [$mailbox['id']]) >= self::MAX_RULES) {
                throw Failure::conflict('limit_reached', 'A mailbox has at most ' . self::MAX_RULES . ' copy rules. Remove one first.');
            }
            if ($this->db->row('SELECT id FROM calendar_copy_rules WHERE mailbox_id = ? AND pair_key = ?', [$mailbox['id'], $pair]) !== null) {
                throw Failure::conflict('already_exists', 'These two calendars already have a rule. Change that rule instead: one rule per pair of calendars, either way round.');
            }
            $now = $this->db->now();
            $publicId = Ids::make(self::PREFIX, $this->clock->now());
            $id = $this->db->insert('calendar_copy_rules', [
                'public_id' => $publicId,
                'tenant_id' => $tenantId,
                'mailbox_id' => $mailbox['id'],
                'store_id' => MailDirectory::storeId(),
                'calendar_a' => $in['calendar_a'],
                'calendar_b' => $in['calendar_b'],
                'pair_key' => $pair,
                'direction' => $in['direction'] ?? 'a_to_b',
                'detail' => $in['detail'] ?? 'busy',
                'all_day' => ($in['all_day'] ?? true) ? 1 : 0,
                'state' => $in['state'] ?? self::ACTIVE,
                'created_at' => $now,
                'created_by_label' => $actor->labelIn($tenantId),
                'updated_at' => $now,
            ]);
            $this->audit->record($actor, $tenantId, 'mailbox.calendar_copy_rule_created', 'mailbox', $mailbox['public_id'], [
                'calendar_copy_rule' => $publicId,
                'calendar_a' => $names[$in['calendar_a']], 'calendar_b' => $names[$in['calendar_b']],
                'direction' => $in['direction'] ?? 'a_to_b', 'detail' => $in['detail'] ?? 'busy', 'state' => $in['state'] ?? self::ACTIVE,
            ]);
            return $id;
        });
        $row = $this->row($id);
        if ($row['state'] === self::ACTIVE) {
            $this->runNow($row);
            $row = $this->row($id);
        }
        return self::toApi($row);
    }

    /**
     * @param array{id: int, public_id: string, address: string, store_id: string, tenant_store_id: string, deleted_at: ?string, kind: string} $mailbox
     * @return array<string, mixed>
     */
    private function updateIn(Actor $actor, int $tenantId, array $mailbox, string $publicId, int $version, mixed $body): array
    {
        $found = $this->find($mailbox['id'], $publicId) ?? throw Failure::notFound('calendar_copy_rule');
        $in = self::input($body, false);
        $this->refuseIfNotWritable($mailbox);
        $set = [];
        foreach (['direction', 'detail', 'state'] as $k) {
            if (isset($in[$k]) && $in[$k] !== $found[$k]) {
                $set[$k] = $in[$k];
            }
        }
        if (isset($in['all_day']) && $in['all_day'] !== ((int) $found['all_day'] === 1)) {
            $set['all_day'] = $in['all_day'] ? 1 : 0;
        }
        if ((int) $found['version'] !== $version) {
            throw Failure::preconditionFailed("The copy rule changed since version $version; it is at version {$found['version']}. Load it again.");
        }
        if ($set !== []) {
            $names = $this->names($mailbox);
            $this->db->transaction(function () use ($actor, $tenantId, $mailbox, $found, $version, $set, $names): void {
                $n = $this->db->execute(
                    'UPDATE calendar_copy_rules SET ' . implode(', ', array_map(static fn (string $k): string => "$k = ?", array_keys($set)))
                    . ', version = version + 1, updated_at = ? WHERE id = ? AND version = ?',
                    [...array_values($set), $this->db->now(), $found['id'], $version],
                );
                if ($n !== 1) {
                    throw Failure::preconditionFailed("The copy rule changed since version $version. Load it again.");
                }
                $action = match (true) {
                    array_keys($set) === ['state'] && $set['state'] === self::PAUSED => 'mailbox.calendar_copy_rule_paused',
                    array_keys($set) === ['state'] => 'mailbox.calendar_copy_rule_resumed',
                    default => 'mailbox.calendar_copy_rule_updated',
                };
                $detail = $set;
                if (isset($detail['all_day'])) {
                    $detail['all_day'] = $detail['all_day'] === 1;
                }
                $this->audit->record($actor, $tenantId, $action, 'mailbox', $mailbox['public_id'], [
                    'calendar_copy_rule' => $found['public_id'],
                    'calendar_a' => $names[$found['calendar_a']] ?? $found['calendar_a'], 'calendar_b' => $names[$found['calendar_b']] ?? $found['calendar_b'],
                    'direction' => $set['direction'] ?? $found['direction'],
                ] + ['changes' => $detail]);
            });
        }
        $row = $this->row((int) $found['id']);
        if ($set !== [] && $row['state'] === self::ACTIVE) {
            $this->runNow($row);
            $row = $this->row((int) $found['id']);
        }
        return self::toApi($row);
    }

    /** @param array{id: int, public_id: string, address: string, store_id: string, tenant_store_id: string, deleted_at: ?string, kind: string} $mailbox */
    private function deleteIn(Actor $actor, int $tenantId, array $mailbox, string $publicId): void
    {
        $found = $this->find($mailbox['id'], $publicId) ?? throw Failure::notFound('calendar_copy_rule');
        $names = $this->names($mailbox);
        // the copies go first: when mk-mail cannot remove them, the rule stays as it was
        $answer = $this->access->ask('calendars/copy-rules/remove', $mailbox, ['address' => $mailbox['address'], 'rule' => ['id' => $found['store_id']]]);
        if ($answer['status'] !== 200) {
            throw Failure::unavailable('mail_server_error', 'The mail server could not remove the rule\'s copies now. Try again later; the rule is kept until then.');
        }
        $this->db->transaction(function () use ($actor, $tenantId, $mailbox, $found, $names, $answer): void {
            $this->db->execute('DELETE FROM calendar_copy_rules WHERE id = ?', [$found['id']]);
            $this->audit->record($actor, $tenantId, 'mailbox.calendar_copy_rule_removed', 'mailbox', $mailbox['public_id'], [
                'calendar_copy_rule' => $found['public_id'],
                'calendar_a' => $names[$found['calendar_a']] ?? $found['calendar_a'], 'calendar_b' => $names[$found['calendar_b']] ?? $found['calendar_b'],
                'direction' => $found['direction'],
                'copies_removed' => is_int($answer['body']['removed'] ?? null) ? $answer['body']['removed'] : 0,
            ]);
        });
    }

    /**
     * Has mk-mail run the rule now, and keeps what it did on the rule. A failure is kept as its reason; it is never
     * the caller's error: the 5-minute round tries again.
     *
     * @param array<string, mixed> $row
     */
    private function runNow(array $row): bool
    {
        $mailbox = ['store_id' => (string) $row['mailbox_store_id'], 'tenant_store_id' => (string) $row['tenant_store_id'], 'address' => strtolower((string) $row['address'])];
        $counts = null;
        $error = null;
        try {
            $answer = $this->access->ask('calendars/copy-rules/run', $mailbox, ['address' => $mailbox['address'], 'rule' => [
                'id' => (string) $row['store_id'],
                'a' => (string) $row['calendar_a'],
                'b' => (string) $row['calendar_b'],
                'direction' => self::ENGINE_DIRECTION[(string) $row['direction']] ?? 'a-to-b',
                'detail' => (string) $row['detail'],
                'skip_all_day' => (int) $row['all_day'] !== 1,
            ]]);
            if ($answer['status'] === 200) {
                $counts = [];
                foreach (self::COUNTS as $k) {
                    $counts[$k] = is_int($answer['body'][$k] ?? null) && $answer['body'][$k] >= 0 ? $answer['body'][$k] : 0;
                }
            } else {
                $code = is_string($answer['body']['error'] ?? null) ? $answer['body']['error'] : '';
                $error = preg_match('/^[a-z_]{1,64}$/', $code) === 1 ? $code : 'mail_server_error';
            }
        } catch (Failure $f) {
            $error = substr($f->errorCode, 0, 64);
        }
        $this->db->execute(
            'UPDATE calendar_copy_rules SET last_run_at = ?, last_run_counts = ?, last_run_error = ? WHERE id = ?',
            [$this->db->now(), $counts === null ? null : json_encode($counts, JSON_THROW_ON_ERROR), $error, $row['id']],
        );
        return $error === null;
    }

    /**
     * The fields of a create (all) or an update (direction, detail, all_day, state); the calendars cannot change.
     *
     * @return array{calendar_a?: string, calendar_b?: string, direction?: string, detail?: string, all_day?: bool, state?: string}
     */
    private static function input(mixed $body, bool $create): array
    {
        if (!is_array($body) || ($body !== [] && array_is_list($body))) {
            throw Failure::field('', 'type', 'The body is an object: {"calendar_a": "…", "calendar_b": "…", "direction": "a_to_b"}.');
        }
        $known = $create ? ['calendar_a', 'calendar_b', 'direction', 'detail', 'all_day', 'state'] : ['direction', 'detail', 'all_day', 'state'];
        $errors = [];
        $out = [];
        foreach ($body as $k => $v) {
            $k = (string) $k;
            if (!in_array($k, $known, true)) {
                $errors[] = in_array($k, ['calendar_a', 'calendar_b'], true)
                    ? ['pointer' => "/$k", 'code' => 'not_changeable', 'message' => 'The calendars of a rule do not change: remove it and make a rule for the other pair.']
                    : ['pointer' => "/$k", 'code' => 'unknown_field', 'message' => "There is no field \"$k\"."];
                continue;
            }
            $ok = match ($k) {
                'calendar_a', 'calendar_b' => is_string($v) && preg_match(CalendarService::CALENDAR_ID, $v) === 1,
                'direction' => is_string($v) && in_array($v, self::DIRECTIONS, true),
                'detail' => is_string($v) && in_array($v, self::DETAILS, true),
                'all_day' => is_bool($v),
                'state' => is_string($v) && in_array($v, [self::ACTIVE, self::PAUSED], true),
            };
            if (!$ok) {
                $errors[] = ['pointer' => "/$k", 'code' => in_array($k, ['calendar_a', 'calendar_b'], true) ? 'format' : 'enum', 'message' => match ($k) {
                    'calendar_a', 'calendar_b' => "$k is a calendar's id from calendars.list.",
                    'direction' => 'direction is one of: a_to_b, b_to_a, both.',
                    'detail' => 'detail is busy (only "Busy" and the times) or whole (title, place, description and the video link).',
                    'all_day' => 'all_day is true or false: whether all-day events marked busy are copied.',
                    'state' => 'state is active or paused.',
                }];
                continue;
            }
            $out[$k] = $v;
        }
        if ($create) {
            foreach (['calendar_a', 'calendar_b'] as $k) {
                if (!array_key_exists($k, $body)) {
                    $errors[] = ['pointer' => "/$k", 'code' => 'required', 'message' => "$k is required: a calendar's id from calendars.list."];
                }
            }
            if (isset($out['calendar_a'], $out['calendar_b']) && $out['calendar_a'] === $out['calendar_b']) {
                $errors[] = ['pointer' => '/calendar_b', 'code' => 'same_calendar', 'message' => 'A rule is between two different calendars.'];
            }
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        /** @var array{calendar_a?: string, calendar_b?: string, direction?: string, detail?: string, all_day?: bool, state?: string} $out */
        return $out;
    }

    /** @param array{deleted_at: ?string, kind: string} $mailbox */
    private function refuseIfNotWritable(array $mailbox): void
    {
        if ($mailbox['deleted_at'] !== null) {
            throw Failure::conflict('mailbox_deleted', 'The mailbox is deleted. Restore it before changing its copy rules.');
        }
        if ($mailbox['kind'] === 'shared') {
            throw Failure::conflict('shared_mailbox', 'A shared mailbox has no calendars of its own.');
        }
    }

    /**
     * The mailbox's calendars that take events, by id: their names.
     *
     * @param array{store_id: string, tenant_store_id: string, address: string} $mailbox
     * @return array<string, string>
     */
    private function calendars(array $mailbox): array
    {
        $answer = $this->access->ask('calendars/list', $mailbox);
        if ($answer['status'] !== 200) {
            throw Failure::unavailable('mail_server_error', 'The mail server could not read the mailbox\'s calendars now. Try again later.');
        }
        $out = [];
        foreach (is_array($answer['body']['calendars'] ?? null) ? $answer['body']['calendars'] : [] as $c) {
            if (is_array($c) && is_string($c['id'] ?? null) && preg_match(CalendarService::CALENDAR_ID, $c['id']) === 1
                && in_array('VEVENT', is_array($c['components'] ?? null) ? $c['components'] : [], true)) {
                $name = MailboxDataAccess::text($c['display_name'] ?? null) ?? MailboxDataAccess::text($c['name'] ?? null, 128) ?? '';
                $out[$c['id']] = mb_substr($name !== '' ? $name : $c['id'], 0, 128);
            }
        }
        return $out;
    }

    /**
     * The calendars' names for the audit, or none when the mail server cannot be asked now (the ids are then named).
     *
     * @param array{store_id: string, tenant_store_id: string, address: string} $mailbox
     * @return array<string, string>
     */
    private function names(array $mailbox): array
    {
        try {
            return $this->calendars($mailbox);
        } catch (Failure) {
            return [];
        }
    }

    /** @return array{id: int, public_id: string, address: string, store_id: string, tenant_store_id: string, deleted_at: ?string, kind: string} */
    private function own(Actor $owner): array
    {
        if (!$owner->isMailbox() || $owner->tenantId === null) {
            throw new \InvalidArgumentException('The rules over JMAP are a signed-in mailbox\'s.');
        }
        $row = $this->db->row(
            'SELECT m.id, m.public_id, m.address, m.store_id, m.deleted_at, m.kind, t.mail_store_id AS tenant_store_id'
            . ' FROM mailboxes m JOIN tenants t ON t.id = m.tenant_id WHERE m.id = ? AND m.tenant_id = ?',
            [$owner->id, $owner->tenantId],
        ) ?? throw Failure::notFound('mailbox');
        return [
            'id' => (int) $row['id'], 'public_id' => (string) $row['public_id'], 'address' => strtolower((string) $row['address']),
            'store_id' => (string) $row['store_id'], 'tenant_store_id' => (string) $row['tenant_store_id'],
            'deleted_at' => $row['deleted_at'] === null ? null : (string) $row['deleted_at'], 'kind' => (string) $row['kind'],
        ];
    }

    /** @return list<array<string, mixed>> */
    private function rows(int $mailboxId): array
    {
        return $this->db->rows('SELECT ' . self::COLUMNS . ' WHERE r.mailbox_id = ? ORDER BY r.public_id', [$mailboxId]);
    }

    /** @return array<string, mixed>|null */
    private function find(int $mailboxId, string $publicId): ?array
    {
        if (!Ids::valid($publicId, self::PREFIX)) {
            return null;
        }
        return $this->db->row('SELECT ' . self::COLUMNS . ' WHERE r.mailbox_id = ? AND r.public_id = ?', [$mailboxId, $publicId]);
    }

    /** @return array<string, mixed> */
    private function row(int $id): array
    {
        return $this->db->row('SELECT ' . self::COLUMNS . ' WHERE r.id = ?', [$id]) ?? throw Failure::notFound('calendar_copy_rule');
    }

    private static function pairKey(string $a, string $b): string
    {
        return strcmp($a, $b) < 0 ? "$a:$b" : "$b:$a";
    }

    /**
     * @param array<string, mixed> $r
     * @return array<string, mixed>
     */
    public static function toApi(array $r): array
    {
        $lastRun = null;
        if ($r['last_run_at'] !== null) {
            $counts = is_string($r['last_run_counts']) ? json_decode($r['last_run_counts'], true) : null;
            $lastRun = ['at' => Time::api((string) $r['last_run_at']), 'error' => $r['last_run_error'] === null ? null : (string) $r['last_run_error']];
            foreach (self::COUNTS as $k) {
                $lastRun[$k] = is_array($counts) && is_int($counts[$k] ?? null) ? $counts[$k] : null;
            }
        }
        return [
            'object' => 'calendar_copy_rule',
            'id' => (string) $r['public_id'],
            'mailbox_id' => (string) $r['mailbox_public_id'],
            'calendar_a' => (string) $r['calendar_a'],
            'calendar_b' => (string) $r['calendar_b'],
            'direction' => (string) $r['direction'],
            'detail' => (string) $r['detail'],
            'all_day' => (int) $r['all_day'] === 1,
            'state' => (string) $r['state'],
            'last_run' => $lastRun,
            'version' => (int) $r['version'],
            'created_at' => Time::api((string) $r['created_at']),
            'updated_at' => Time::api((string) $r['updated_at']),
        ];
    }
}
