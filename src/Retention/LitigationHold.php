<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Retention;

use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Fields;
use Mailkern\Tenancy\Actor;

/**
 * Litigation hold (M8.3, work item #468; docs/MAILSERVER.md, section 7): on one mailbox (mailboxes.hold_*) or on every
 * mailbox of a tenant (tenants.mail_hold_*). While a hold is on, mk-mail keeps every message the mailbox loses, by a
 * client or by retention, where no client sees it (mailserver/internal/store/hold.go), and the mailbox or tenant cannot
 * be erased. mk-mail learns the holds from GET /internal/v1/stores/{store}/retention (MailDirectory::retention).
 *
 * A tenant's hold covers that tenant's own mailboxes only, never its child tenants': each tenant is held on purpose
 * (work item #969, the owner's yes of 2026-12-18).
 *
 * Who may lift a hold (#969): only someone at a level above whoever placed it, and a platform operator always. The
 * levels are counted from the held tenant: LEVEL_TENANT, its own members and API keys; LEVEL_MANAGING, its managing
 * (parent) tenant's members and keys; LEVEL_OPERATOR, a platform operator. A hold from before #969 has no level and
 * counts as LEVEL_TENANT. Lifting also asks for the mailbox's address or the tenant's name, typed in `confirm`: what
 * the hold kept is removed 24 hours later.
 *
 * The input is the object `litigation_hold`: {"on": true, "reason": "a case or matter reference"} places a hold, a
 * reason of 1 to 255 characters required; {"on": false, "confirm": "..."} lifts it, and a reason sent with it is
 * dropped. Sent again while on, a new reason replaces the old (whoever may place a hold may change its reason).
 */
final class LitigationHold
{
    public const int MAX_REASON = 255;

    public const int LEVEL_TENANT = 1;
    public const int LEVEL_MANAGING = 2;
    public const int LEVEL_OPERATOR = 3;

    /** The level as the API shows it, in `placed_from`. */
    public const array LEVEL_NAMES = [self::LEVEL_TENANT => 'tenant', self::LEVEL_MANAGING => 'managing_tenant', self::LEVEL_OPERATOR => 'operator'];

    /**
     * Checks `litigation_hold` in $input into $fields, as ['on' => bool, 'reason' => ?string, 'confirm' => ?string].
     *
     * @param array<string, mixed> $input
     */
    public static function rules(Fields $fields, array $input): void
    {
        if (!array_key_exists('litigation_hold', $input)) {
            return;
        }
        $hold = $input['litigation_hold'];
        if (!is_array($hold) || ($hold !== [] && array_is_list($hold))) {
            $fields->error('litigation_hold', 'type', 'The litigation hold must be an object, for example {"on": true, "reason": "Case 2026-14"}.');
            return;
        }
        foreach (array_keys($hold) as $name) {
            if (!in_array($name, ['on', 'reason', 'confirm'], true)) {
                $fields->error('litigation_hold/' . $name, 'unknown_field', "The litigation hold has no field \"$name\".");
                return;
            }
        }
        if (!is_bool($hold['on'] ?? null)) {
            $fields->error('litigation_hold/on', 'required', 'Say whether the hold is on: true or false.');
            return;
        }
        $confirm = $hold['confirm'] ?? null;
        if ($confirm !== null && (!is_string($confirm) || mb_strlen($confirm) > 320)) {
            $fields->error('litigation_hold/confirm', 'type', 'The confirmation is the mailbox\'s address or the tenant\'s name, as text.');
            return;
        }
        if (!$hold['on']) {
            // a reason sent with it (an edit form keeps the old one in its box) is not kept: the hold has none now
            $fields->accept('litigation_hold', ['on' => false, 'reason' => null, 'confirm' => $confirm === null ? null : trim($confirm)]);
            return;
        }
        $reason = $hold['reason'] ?? null;
        $reason = is_string($reason) ? trim($reason) : $reason;
        if (!is_string($reason) || $reason === '' || mb_strlen($reason) > self::MAX_REASON || preg_match('/[\x00-\x1f\x7f]/u', $reason) === 1) {
            $fields->error('litigation_hold/reason', 'required', 'Give the reason for the hold, a case or matter reference of 1 to ' . self::MAX_REASON . ' characters on one line.');
            return;
        }
        $fields->accept('litigation_hold', ['on' => true, 'reason' => $reason, 'confirm' => null]);
    }

    /**
     * The actor's level in the held tenant: a platform operator (and the command line) is LEVEL_OPERATOR; a member of
     * the managing tenant acting in its child, or that tenant's API key, LEVEL_MANAGING; anyone else LEVEL_TENANT.
     */
    public static function level(Actor $actor, int $tenantId): int
    {
        if ($actor->operator) {
            return self::LEVEL_OPERATOR;
        }
        if ($actor->isApiKey()) {
            return $actor->reachesAsParent($tenantId) ? self::LEVEL_MANAGING : self::LEVEL_TENANT;
        }
        if ($actor->isUser() && isset($actor->tenants[$tenantId]['via'])) {
            return self::LEVEL_MANAGING;
        }
        return self::LEVEL_TENANT;
    }

    /** Who may lift a hold placed from $level (null: before #969), in words for an error or a page. */
    public static function whoLifts(?int $level, bool $hasManaging): string
    {
        $placed = $level ?? self::LEVEL_TENANT;
        if ($placed === self::LEVEL_TENANT && $hasManaging) {
            return 'a member or API key of the managing tenant, or a platform operator';
        }
        return 'a platform operator';
    }

    /**
     * What a requested hold changes, given the current one: the columns to set (under $prefix: "hold" for a mailbox,
     * "mail_hold" for a tenant) and the audit event's action ("hold_placed", "hold_updated", "hold_removed"), or null
     * when nothing changes. Lifting is refused (403 hold_lift_level) below the level that placed the hold, and
     * without $confirmAs typed in `confirm` (422 confirm_mismatch, case and surrounding spaces aside).
     *
     * @param array{on: bool, reason: ?string, confirm?: ?string} $want
     * @return array{set: array<string, string|int|null>, action: string, detail: array<string, mixed>}|null
     */
    public static function change(array $want, ?string $currentAt, ?string $currentReason, ?int $currentLevel, string $prefix, string $now, string $byLabel, int $actorLevel, bool $hasManaging, string $confirmAs): ?array
    {
        $on = $currentAt !== null;
        if ($want['on'] && !$on) {
            return ['set' => ["{$prefix}_at" => $now, "{$prefix}_reason" => $want['reason'], "{$prefix}_by_label" => mb_substr($byLabel, 0, 254), "{$prefix}_by_level" => $actorLevel], 'action' => 'hold_placed', 'detail' => ['reason' => $want['reason'], 'placed_from' => self::LEVEL_NAMES[$actorLevel]]];
        }
        if ($want['on'] && $want['reason'] !== $currentReason) {
            return ['set' => ["{$prefix}_reason" => $want['reason']], 'action' => 'hold_updated', 'detail' => ['reason' => ['from' => $currentReason, 'to' => $want['reason']]]];
        }
        if (!$want['on'] && $on) {
            $placed = $currentLevel ?? self::LEVEL_TENANT;
            if ($actorLevel !== self::LEVEL_OPERATOR && $actorLevel <= $placed) {
                throw Failure::forbidden('hold_lift_level', 'This hold can only be lifted by someone above whoever placed it: ' . self::whoLifts($currentLevel, $hasManaging) . '.');
            }
            if (mb_strtolower(trim((string) ($want['confirm'] ?? ''))) !== mb_strtolower(trim($confirmAs))) {
                throw Failure::field('/litigation_hold/confirm', 'confirm_mismatch', "To lift the hold, type \"$confirmAs\": what the hold kept is removed 24 hours later.");
            }
            return ['set' => ["{$prefix}_at" => null, "{$prefix}_reason" => null, "{$prefix}_by_label" => null, "{$prefix}_by_level" => null], 'action' => 'hold_removed', 'detail' => ['was' => $currentReason, 'since' => $currentAt, 'placed_from' => self::LEVEL_NAMES[$placed]]];
        }
        return null;
    }
}
