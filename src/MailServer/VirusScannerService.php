<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Kernel\Failure;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\TenantRepository;

/**
 * The virus scanner's state (docs/VIRUS-SCANNING.md sections 5 and 8, slice V5; virus_scanner.get): what mk-mail's
 * /healthz says under virus_scanning, for the Spam tab's Virus scanning card and the platform dashboard.
 *
 * - `available` true: mk-mail has a scanner (MK_MAIL_SCAN_ADDR), and `state` is its own: ok, unreachable, or unknown
 *   before its first question. false: mk-mail answered without one, so nothing is scanned (`state` off). null: the
 *   control plane could not ask (no MAILSERVER_URL, or mk-mail did not answer), `state` unknown.
 * - Every field is checked before it is passed on: an engine or signature version of printable ASCII and bounded,
 *   times in RFC 3339, the two known warnings only. Anything else is left out, never shown as it came.
 *
 * The scanner is the platform's, one for every tenant, so the tenant only says who may read it: anyone with spam:read
 * in it. Operators may leave it out.
 */
final class VirusScannerService
{
    public const array STATES = ['ok', 'unreachable', 'unknown', 'off'];
    public const array WARNINGS = ['scan_unreachable', 'scan_signatures_stale'];

    public function __construct(
        private readonly TenantRepository $tenants,
        private readonly ?MailServerHealth $health,
    ) {
    }

    /** @return array<string, mixed> */
    public function get(Actor $actor, ?string $tenantPublicId): array
    {
        $this->authorize($actor, $tenantPublicId);
        return $this->state();
    }

    /**
     * The state as the API gives it, without a check of who asks (the caller has done that).
     *
     * @return array{object: string, available: ?bool, state: string, scanner: ?string, engine: ?string, signatures: ?string, signatures_date: ?string, signatures_age_seconds: ?int, checked_at: ?string, unreachable_seconds: ?int, warnings: list<string>}
     */
    public function state(): array
    {
        $out = [
            'object' => 'virus_scanner', 'available' => null, 'state' => 'unknown', 'scanner' => null, 'engine' => null,
            'signatures' => null, 'signatures_date' => null, 'signatures_age_seconds' => null, 'checked_at' => null,
            'unreachable_seconds' => null, 'warnings' => [],
        ];
        if ($this->health === null) {
            return $out;
        }
        try {
            $health = $this->health->health();
        } catch (MailServerUnavailable) {
            return $out;
        }
        $v = $health['virus_scanning'] ?? null;
        if ($v === null) {
            return ['available' => false, 'state' => 'off'] + $out;
        }
        if (!is_array($v)) {
            return $out;
        }
        $state = in_array($v['state'] ?? null, ['ok', 'unreachable', 'unknown'], true) ? (string) $v['state'] : 'unknown';
        $warnings = array_values(array_unique(array_filter(
            is_array($v['warnings'] ?? null) ? $v['warnings'] : [],
            static fn (mixed $w): bool => in_array($w, self::WARNINGS, true),
        )));
        return [
            'available' => true,
            'state' => $state,
            'scanner' => self::token($v['scanner'] ?? null, 32),
            'engine' => $state === 'ok' ? self::token($v['engine'] ?? null, 64) : null,
            'signatures' => $state === 'ok' ? self::token($v['signatures'] ?? null, 32) : null,
            'signatures_date' => $state === 'ok' ? self::time($v['signatures_date'] ?? null) : null,
            'signatures_age_seconds' => $state === 'ok' ? self::seconds($v['signatures_age_seconds'] ?? null) : null,
            'checked_at' => self::time($v['checked_at'] ?? null),
            'unreachable_seconds' => $state === 'unreachable' ? self::seconds($v['unreachable_seconds'] ?? null) : null,
            'warnings' => $warnings,
        ] + $out;
    }

    private function authorize(Actor $actor, ?string $publicId): void
    {
        if ($actor->operator && $publicId === null) {
            return;
        }
        if ($actor->isApiKey() && $publicId === null) {
            Access::requireScope($actor, Scope::SPAM_READ, (int) $actor->tenantId);
            return;
        }
        if ($publicId === null) {
            throw Failure::field('/tenant', 'required', 'Name the tenant whose virus scanning you want to read.');
        }
        $tenant = $this->tenants->find($publicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, Scope::SPAM_READ, $tenant->id);
    }

    /** Printable ASCII and spaces, at most $max bytes, else null. */
    private static function token(mixed $v, int $max): ?string
    {
        return is_string($v) && $v !== '' && strlen($v) <= $max && preg_match('/^[\x20-\x7e]+$/', $v) === 1 ? $v : null;
    }

    private static function seconds(mixed $v): ?int
    {
        return is_int($v) && $v >= 0 && $v <= 100 * 365 * 86400 ? $v : null;
    }

    /** RFC 3339 as mk-mail writes it, given back in the API's form; anything else null. */
    private static function time(mixed $v): ?string
    {
        $t = is_string($v) && strlen($v) <= 40 ? MailTrace::time($v) : null;
        return $t?->format('Y-m-d\TH:i:s\Z');
    }
}
