<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Audit;

use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Time;

/**
 * What the audit log is narrowed to beyond the tenant (work item #709): one action or a family of them
 * ("api_key" for every api_key.* action), part of who did it, and a time range (since inclusive, until
 * exclusive). Read from the query of GET /v1/audit-events; every field error of a request is reported at once.
 */
final readonly class AuditFilter
{
    public const int MAX_ACTOR = 254;

    public function __construct(
        public ?string $action = null,
        public ?string $actor = null,
        /** database time (UTC, Y-m-d H:i:s.v), inclusive */
        public ?string $since = null,
        /** database time (UTC, Y-m-d H:i:s.v), exclusive */
        public ?string $until = null,
    ) {
    }

    /** @param array<string, mixed> $query */
    public static function fromQuery(array $query): self
    {
        $errors = [];
        $text = static fn (string $name): ?string => isset($query[$name]) && is_string($query[$name]) && trim($query[$name]) !== '' ? trim($query[$name]) : null;

        $action = $text('action');
        if ($action !== null && preg_match('/^[a-z_]{1,30}(?:\.[a-z_]{1,29})?$/', $action) !== 1) {
            $errors[] = ['pointer' => '/action', 'code' => 'format', 'message' => 'Action looks like "api_key.created", or "api_key" for every action on API keys.'];
            $action = null;
        }
        $actor = $text('actor');
        if ($actor !== null && mb_strlen($actor) > self::MAX_ACTOR) {
            $errors[] = ['pointer' => '/actor', 'code' => 'max_length', 'message' => 'Who did it can be at most ' . self::MAX_ACTOR . ' characters.'];
        }
        $times = [];
        foreach (['since' => 'From', 'until' => 'Until'] as $name => $label) {
            $v = $text($name);
            if ($v === null) {
                $times[$name] = null;
                continue;
            }
            $times[$name] = Time::fromApi($v);
            if ($times[$name] === null) {
                $errors[] = ['pointer' => "/$name", 'code' => 'format', 'message' => "$label is a date and time like 2026-12-06T12:00:00Z."];
            }
        }
        if ($times['since'] !== null && $times['until'] !== null && $times['since'] >= $times['until']) {
            $errors[] = ['pointer' => '/until', 'code' => 'range', 'message' => 'From must be before Until.'];
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        return new self($action, $actor, $times['since'], $times['until']);
    }
}
