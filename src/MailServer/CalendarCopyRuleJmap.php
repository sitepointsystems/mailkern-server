<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Actor;

/**
 * Copy rules over JMAP (work item #1144, slice S2): the control plane's half of the methods of the capability
 * urn:mailkern:params:jmap:calendarcopyrules (mk-mail offers the capability itself, with the limits named here as
 * CalendarCopyRuleService's constants), CalendarCopyRule/get and CalendarCopyRule/set, which
 * mk-mail hands on through the internal API with the mailbox that signed in (as the AI and linked accounts calls do).
 * The mailbox is the actor and reaches its own rules only; the rules are CalendarCopyRuleService's.
 *
 * A rule over JMAP: {id, calendarA, calendarB, direction, detail, allDay, state, lastRun, created, updated}, with the
 * API's values (direction a_to_b, b_to_a or both; detail busy or whole; state active or paused). calendarA and
 * calendarB are the Calendar ids of the session, which are the calendars' store ids. /set takes create, update and
 * destroy; a refusal is a SetError of type invalidProperties (with the properties), notFound, forbidden (a shared or
 * deleted mailbox), alreadyExists, overQuota (the limit) or serverUnavailable, with the service's sentence.
 */
final class CalendarCopyRuleJmap
{
    public const string CAPABILITY = 'urn:mailkern:params:jmap:calendarcopyrules';
    public const array METHODS = ['CalendarCopyRule/get', 'CalendarCopyRule/set'];
    /** A JMAP property and the API field it is. */
    private const array PROPERTIES = [
        'calendarA' => 'calendar_a', 'calendarB' => 'calendar_b', 'direction' => 'direction', 'detail' => 'detail',
        'allDay' => 'all_day', 'state' => 'state',
    ];
    private const int MAX_SET = 50;

    public function __construct(private readonly CalendarCopyRuleService $rules)
    {
    }

    /**
     * @param array<string, mixed> $arguments
     * @return array{response: array<string, mixed>}|array{error: array<string, mixed>}
     */
    public function call(Actor $mailbox, string $method, array $arguments): array
    {
        if (!$mailbox->isMailbox()) {
            throw new \InvalidArgumentException('The copy rules over JMAP are a signed-in mailbox\'s.');
        }
        return match ($method) {
            'CalendarCopyRule/get' => $this->get($mailbox, $arguments),
            'CalendarCopyRule/set' => $this->set($mailbox, $arguments),
            default => ['error' => ['type' => 'unknownMethod']],
        };
    }

    /**
     * @param array<string, mixed> $args
     * @return array{response: array<string, mixed>}|array{error: array<string, mixed>}
     */
    private function get(Actor $mailbox, array $args): array
    {
        $unknown = array_values(array_diff(array_keys($args), ['ids', 'properties']));
        if ($unknown !== []) {
            return ['error' => ['type' => 'invalidArguments', 'description' => 'These arguments are not taken: ' . implode(', ', $unknown) . '.', 'properties' => $unknown]];
        }
        $ids = $args['ids'] ?? null;
        if ($ids !== null && (!is_array($ids) || !array_is_list($ids) || array_filter($ids, 'is_string') !== $ids)) {
            return ['error' => ['type' => 'invalidArguments', 'description' => 'ids is null or a list of rule ids.', 'properties' => ['ids']]];
        }
        try {
            $all = $this->rules->listAsOwner($mailbox);
        } catch (Failure $f) {
            return ['error' => self::methodError($f)];
        }
        $byId = [];
        foreach ($all as $r) {
            $byId[$r['id']] = self::toJmap($r);
        }
        if ($ids === null) {
            return ['response' => ['list' => array_values($byId), 'notFound' => []]];
        }
        $list = [];
        $notFound = [];
        foreach (array_unique($ids) as $id) {
            isset($byId[$id]) ? $list[] = $byId[$id] : $notFound[] = $id;
        }
        return ['response' => ['list' => $list, 'notFound' => $notFound]];
    }

    /**
     * @param array<string, mixed> $args
     * @return array{response: array<string, mixed>}|array{error: array<string, mixed>}
     */
    private function set(Actor $mailbox, array $args): array
    {
        $unknown = array_values(array_diff(array_keys($args), ['create', 'update', 'destroy']));
        if ($unknown !== []) {
            return ['error' => ['type' => 'invalidArguments', 'description' => 'These arguments are not taken: ' . implode(', ', $unknown) . '.', 'properties' => $unknown]];
        }
        $create = $args['create'] ?? [];
        $update = $args['update'] ?? [];
        $destroy = $args['destroy'] ?? [];
        if (!is_array($create) || !is_array($update) || !is_array($destroy) || ($destroy !== [] && !array_is_list($destroy))) {
            return ['error' => ['type' => 'invalidArguments', 'description' => 'create and update are objects by id, destroy a list of ids.']];
        }
        if (count($create) + count($update) + count($destroy) > self::MAX_SET) {
            return ['error' => ['type' => 'requestTooLarge', 'description' => 'At most ' . self::MAX_SET . ' changes in one call.']];
        }
        $out = ['created' => null, 'updated' => null, 'destroyed' => null, 'notCreated' => null, 'notUpdated' => null, 'notDestroyed' => null];
        foreach ($create as $cid => $object) {
            try {
                $made = $this->rules->createAsOwner($mailbox, self::fields($object));
                $out['created'][(string) $cid] = self::toJmap($made);
            } catch (Failure $f) {
                $out['notCreated'][(string) $cid] = self::setError($f);
            }
        }
        foreach ($update as $id => $patch) {
            try {
                $this->rules->updateAsOwner($mailbox, (string) $id, self::fields($patch));
                $out['updated'][(string) $id] = null;
            } catch (Failure $f) {
                $out['notUpdated'][(string) $id] = self::setError($f);
            }
        }
        foreach ($destroy as $id) {
            try {
                $this->rules->deleteAsOwner($mailbox, is_string($id) ? $id : '');
                $out['destroyed'][] = $id;
            } catch (Failure $f) {
                $out['notDestroyed'][is_string($id) ? $id : ''] = self::setError($f);
            }
        }
        return ['response' => $out];
    }

    /** @return array<string, mixed>|string the JMAP object as the service's fields; anything else as it is, for its refusal */
    private static function fields(mixed $object): mixed
    {
        if (!is_array($object)) {
            return $object;
        }
        $out = [];
        foreach ($object as $k => $v) {
            $out[self::PROPERTIES[$k] ?? (string) $k] = $v;
        }
        return $out;
    }

    /**
     * @param array<string, mixed> $r
     * @return array<string, mixed>
     */
    private static function toJmap(array $r): array
    {
        $run = $r['last_run'];
        return [
            'id' => $r['id'],
            'calendarA' => $r['calendar_a'],
            'calendarB' => $r['calendar_b'],
            'direction' => $r['direction'],
            'detail' => $r['detail'],
            'allDay' => $r['all_day'],
            'state' => $r['state'],
            'lastRun' => $run,
            'created' => $r['created_at'],
            'updated' => $r['updated_at'],
        ];
    }

    /** @return array<string, mixed> a refusal as a SetError, the property names JMAP's */
    private static function setError(Failure $f): array
    {
        if ($f->errorCode === 'validation_failed') {
            $back = array_flip(self::PROPERTIES);
            $properties = [];
            $messages = [];
            foreach (is_array($f->extra['errors'] ?? null) ? $f->extra['errors'] : [] as $e) {
                $field = ltrim((string) ($e['pointer'] ?? ''), '/');
                if ($field !== '') {
                    $properties[] = $back[$field] ?? $field;
                }
                $messages[] = (string) ($e['message'] ?? '');
            }
            return ['type' => 'invalidProperties', 'description' => trim(implode(' ', $messages)), 'properties' => array_values(array_unique($properties))];
        }
        $type = match ($f->errorCode) {
            'not_found' => 'notFound',
            'already_exists' => 'alreadyExists',
            'limit_reached' => 'overQuota',
            'mailbox_deleted', 'shared_mailbox' => 'forbidden',
            default => $f->status >= 500 || $f->status === 429 ? 'serverUnavailable' : 'invalidProperties',
        };
        return ['type' => $type, 'description' => $f->detail];
    }

    /** @return array<string, mixed> */
    private static function methodError(Failure $f): array
    {
        return ['type' => $f->status >= 500 ? 'serverUnavailable' : 'forbidden', 'description' => $f->detail];
    }
}
