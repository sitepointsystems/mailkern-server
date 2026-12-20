<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Api\ApiResult;
use Mailkern\Domains\DomainState;
use Mailkern\SesConnections\ConnectionState;
use Mailkern\Tenancy\Scope;
use Mailkern\Usage\UsageRecorder;

/**
 * The figures of a tenant's dashboard (work item #738, slice 3 of #719): sending against the daily limit with the
 * last 14 days as bars and the shares of what happened to it; the health of the sending domains, the mail domains
 * and the SES connections; the mailboxes; the quarantine; the last mail traces and audit entries; and, while the
 * tenant is not set up, a Get started checklist. Everything is read through the API as the signed-in person, so a
 * part their role may not read is left out (null), never shown empty. Nothing here changes anything: "Check now"
 * opens the same dialog as on the section's own page, and only for someone allowed to run it.
 */
final class TenantDashboard
{
    /** Days in the sending bars. */
    public const int DAYS = 14;
    /** The most items of each kind the health tile reads, and the most it lists. */
    private const int HEALTH_READ = 100;
    private const int HEALTH_SHOWN = 8;
    /** The most mailboxes read for the paused counts (pages of 100). */
    private const int MAILBOX_PAGES = 5;
    /** Held messages counted before the tile says "100 or more". */
    private const int QUARANTINE_READ = 100;
    /** Recent traces and audit entries. */
    private const int RECENT = 10;

    /** Tone of each state: ok, warn or bad (shown as a dot next to the state's words, never colour alone). */
    public const array CONNECTION_TONES = [
        ConnectionState::READY => 'ok', ConnectionState::SANDBOX => 'warn', ConnectionState::FEEDBACK_PENDING => 'warn',
        ConnectionState::PENDING_CREDENTIALS => 'warn', ConnectionState::PAUSED => 'warn',
        ConnectionState::CREDENTIALS_INVALID => 'bad', ConnectionState::DEGRADED => 'bad',
    ];
    public const array DOMAIN_TONES = [DomainState::VERIFIED => 'ok', DomainState::PENDING => 'warn', DomainState::VERIFYING => 'warn', DomainState::FAILING => 'bad'];
    public const array MAIL_DOMAIN_TONES = ['complete' => 'ok', 'incomplete' => 'warn', 'unchecked' => 'warn'];
    /** What a mail domain's DNS state means, in plain words (its API gives no sentence of its own). */
    private const array MAIL_DOMAIN_REASONS = [
        'complete' => 'Every record it needs is found.',
        'incomplete' => 'A record is missing or differs: open the domain to see which, and publish it as shown.',
        'unchecked' => 'Mailkern checks its DNS records within minutes, or check it now.',
    ];
    public const array TRACE_TONES = ['accepted' => 'ok', 'tag' => 'warn', 'quarantine' => 'warn', 'rejected' => 'bad'];
    private const array TONE_ORDER = ['bad' => 0, 'warn' => 1, 'ok' => 2];

    /**
     * Every figure of the dashboard, each null where the person's role may not read it.
     *
     * @param array<string, mixed> $parent the tenant context of Pages::tenantContext
     * @return array<string, mixed>
     */
    public static function build(UiContext $ctx, array $parent): array
    {
        $tenant = (string) $parent['id'];
        $base = '/tenants/' . rawurlencode($tenant);
        $mailDomains = self::all($ctx, 'mail_domains.list', $tenant, self::HEALTH_READ);
        $domains = self::all($ctx, 'domains.list', $tenant, self::HEALTH_READ);
        $connections = self::all($ctx, 'ses_connections.list', $tenant, self::HEALTH_READ);
        $mailboxes = self::mailboxes($ctx, $tenant, $base, $mailDomains);
        $sending = self::sending($ctx, $tenant, $base, $parent['usage'] ?? null);
        if ($mailboxes !== null) {
            // #1550: "X of Y used" beside the fullest mailbox, where the tenant has a storage cap
            $storage = $sending['storage'] ?? null;
            $mailboxes['storage'] = is_array($storage) && $storage['percent'] !== null ? $storage + ['href' => "$base/usage"] : null;
        }
        return [
            'sending' => $sending,
            'health' => self::health($ctx, $tenant, $base, $domains, $mailDomains, $connections),
            'mailboxes' => $mailboxes,
            'quarantine' => self::quarantine($ctx, $tenant, $base),
            'traces' => self::traces($ctx, $tenant, $base),
            'audit' => self::audit($ctx, $tenant, $base),
            'start' => self::start($ctx, $tenant, $base, $mailDomains, $mailboxes),
        ];
    }

    /**
     * Today against the limit (the sidebar's figure), the last 14 days of messages SES accepted as bars, and what
     * became of the 14 days' messages: delivered, bounced and complained about, as shares of those accepted; and
     * held by the limit, as a share of today's sent and held.
     *
     * @param array<string, mixed>|null $today the usage box of Pages::tenantContext
     * @return array<string, mixed>|null
     */
    private static function sending(UiContext $ctx, string $tenant, string $base, ?array $today): ?array
    {
        // The default range is 30 days up to today (UTC, by the API's own clock): enough for the bars.
        $result = $ctx->call('usage.list', [], ['tenant' => $tenant, 'limit' => 1000]);
        if (!$result->ok() || $today === null) {
            return null;
        }
        $byDay = [];
        foreach ((array) $result->body['data'] as $row) {
            $byDay[(string) $row['day']][(string) $row['metric']] = (int) $row['count'];
        }
        $to = new \DateTimeImmutable((string) $result->body['to'], new \DateTimeZone('UTC'));
        $retained = (string) $result->body['retained_since'];
        $counts = [];
        for ($i = self::DAYS - 1; $i >= 0; $i--) {
            $day = $to->modify("-$i day")->format('Y-m-d');
            $counts[$day] = $day < $retained ? null : ($byDay[$day] ?? []);
        }
        $totals = [UsageRecorder::ACCEPTED => 0, UsageRecorder::DELIVERED => 0, UsageRecorder::BOUNCED => 0, UsageRecorder::COMPLAINED => 0];
        $sent = [];
        foreach ($counts as $day => $metrics) {
            foreach ($totals as $metric => $_) {
                $totals[$metric] += (int) ($metrics[$metric] ?? 0);
            }
            $sent[$day] = $metrics === null ? null : (int) ($metrics[UsageRecorder::ACCEPTED] ?? 0);
        }
        $accepted = $totals[UsageRecorder::ACCEPTED];
        $held = (int) $today['held_by_limit'];
        $share = static fn (int $n, int $of): ?string => $of === 0 ? null : self::percent($n * 100 / $of);
        $shares = [
            ['key' => 'delivered', 'label' => 'Delivered', 'count' => $totals[UsageRecorder::DELIVERED], 'percent' => $share($totals[UsageRecorder::DELIVERED], $accepted), 'tone' => 'ok', 'of' => 'of messages sent in 14 days'],
            ['key' => 'bounced', 'label' => 'Bounced', 'count' => $totals[UsageRecorder::BOUNCED], 'percent' => $share($totals[UsageRecorder::BOUNCED], $accepted), 'tone' => 'warn', 'of' => 'of messages sent in 14 days'],
            ['key' => 'complained', 'label' => 'Complaints', 'count' => $totals[UsageRecorder::COMPLAINED], 'percent' => $share($totals[UsageRecorder::COMPLAINED], $accepted), 'tone' => 'bad', 'of' => 'of messages sent in 14 days'],
            ['key' => 'held', 'label' => 'Held by the limit', 'count' => $held, 'percent' => $share($held, (int) $today['sent'] + $held), 'tone' => 'bad', 'of' => 'of today\'s messages, waiting'],
        ];
        return [
            'today' => $today,
            'bars' => self::bars($sent),
            'accepted' => $accepted,
            'shares' => $shares,
            'held_href' => "$base/messages?message_state=queued",
            'href' => "$base/usage",
            // #1550: the tenant's mail storage against its cap, for the Mailboxes tile
            'storage' => is_array($result->body['storage'] ?? null) ? $result->body['storage'] : null,
        ];
    }

    /**
     * A share in words: whole numbers from 10 %, one decimal below (a complaint rate of 0.1 % matters), and never
     * "0" for a share that is not nothing.
     */
    public static function percent(float $p): string
    {
        if ($p >= 9.95) {
            return (string) (int) round($p);
        }
        if ($p > 0 && $p < 0.1) {
            return '< 0.1';
        }
        return rtrim(rtrim(number_format($p, 1, '.', ''), '0'), '.');
    }

    /**
     * The bars of the sparkline, in SVG units of a 14 by 4 box per day: the highest day fills 36 of 40, a day
     * with any mail is at least 2 high so it shows, a day before the kept range is marked as gone.
     *
     * @param array<string, int|null> $sent messages per day, oldest first; null for a day no longer kept
     * @return array{days: list<array{day: string, short: string, count: ?int, x: int, y: float, height: float}>, max: int, total: int, width: int, label: string}
     */
    public static function bars(array $sent): array
    {
        $max = max(0, ...array_map(static fn (?int $n): int => (int) $n, array_values($sent)));
        $days = [];
        $i = 0;
        foreach ($sent as $day => $count) {
            $height = $count === null || $count === 0 || $max === 0 ? 0.0 : max(2.0, round($count * 36 / $max, 1));
            $date = \DateTimeImmutable::createFromFormat('!Y-m-d', (string) $day);
            $days[] = ['day' => (string) $day, 'short' => $date === false ? (string) $day : $date->format('j M'), 'count' => $count, 'x' => $i * 10 + 1, 'y' => 40 - $height, 'height' => $height];
            $i++;
        }
        $total = array_sum(array_map(static fn (?int $n): int => (int) $n, $sent));
        $label = $total === 0
            ? 'No messages sent in the last ' . count($sent) . ' days.'
            : sprintf('Messages sent per day, the last %d days: %s in all, at most %s in a day.', count($sent), number_format($total), number_format($max));
        return ['days' => $days, 'max' => $max, 'total' => $total, 'width' => count($sent) * 10, 'label' => $label];
    }

    /**
     * The sending domains, mail domains and SES connections with their state, worst first, each with its plain
     * words and, for someone allowed to, "Check now".
     *
     * @param list<array<string, mixed>>|null $domains
     * @param list<array<string, mixed>>|null $mailDomains
     * @param list<array<string, mixed>>|null $connections
     * @return array<string, mixed>|null
     */
    private static function health(UiContext $ctx, string $tenant, string $base, ?array $domains, ?array $mailDomains, ?array $connections): ?array
    {
        if ($domains === null && $mailDomains === null && $connections === null) {
            return null;
        }
        $items = [];
        $groups = [];
        if ($connections !== null) {
            $can = $ctx->can(Scope::SES_CONNECTIONS_WRITE, $tenant);
            foreach ($connections as $c) {
                $at = "$base/ses-connections/" . rawurlencode((string) $c['id']);
                $items[] = self::healthItem('SES connection', (string) $c['name'], (string) $c['state'], ConnectionState::LABELS, self::CONNECTION_TONES, (string) $c['state_reason'], $at, $can ? "$at/check" : null);
            }
            $groups[] = ['label' => 'SES connections', 'count' => count($connections), 'href' => "$base/ses-connections"];
        }
        if ($domains !== null) {
            $can = $ctx->can(Scope::DOMAINS_WRITE, $tenant);
            foreach ($domains as $d) {
                $at = "$base/domains/" . rawurlencode((string) $d['id']);
                $items[] = self::healthItem('Sending domain', (string) $d['domain'], (string) $d['state'], DomainState::LABELS, self::DOMAIN_TONES, (string) $d['state_reason'], $at, $can ? "$at/check" : null);
            }
            $groups[] = ['label' => 'Sending domains', 'count' => count($domains), 'href' => "$base/domains"];
        }
        if ($mailDomains !== null) {
            $can = $ctx->can(Scope::MAIL_DOMAINS_WRITE, $tenant);
            foreach ($mailDomains as $d) {
                $at = "$base/mail-domains/" . rawurlencode((string) $d['id']);
                $status = (string) $d['dns_status'];
                $reason = self::MAIL_DOMAIN_REASONS[$status] ?? '';
                if (($d['inbound_enabled'] ?? true) === false) {
                    $reason = trim($reason . ' Inbound mail is turned off.');
                }
                $items[] = self::healthItem('Mail domain', (string) $d['domain'], $status, MailDomainPages::DNS_STATUS_LABELS, self::MAIL_DOMAIN_TONES, $reason, $at, $can ? "$at/check" : null);
            }
            $groups[] = ['label' => 'Mail domains', 'count' => count($mailDomains), 'href' => "$base/mail-domains"];
        }
        // Worst first; within a tone, in the order above (connections, sending domains, mail domains).
        $order = array_keys($items);
        usort($order, static fn (int $a, int $b): int => [self::TONE_ORDER[$items[$a]['tone']], $a] <=> [self::TONE_ORDER[$items[$b]['tone']], $b]);
        $sorted = array_map(static fn (int $i): array => $items[$i], $order);
        $attention = count(array_filter($items, static fn (array $i): bool => $i['tone'] !== 'ok'));
        return [
            'items' => array_slice($sorted, 0, self::HEALTH_SHOWN),
            'more' => max(0, count($sorted) - self::HEALTH_SHOWN),
            'total' => count($items),
            'attention' => $attention,
            'failing' => count(array_filter($items, static fn (array $i): bool => $i['tone'] === 'bad')),
            'groups' => $groups,
        ];
    }

    /**
     * @param array<string, string> $labels
     * @param array<string, string> $tones
     * @return array{kind: string, name: string, state: string, state_label: string, tone: string, reason: string, href: string, check: ?string}
     */
    private static function healthItem(string $kind, string $name, string $state, array $labels, array $tones, string $reason, string $href, ?string $check): array
    {
        return ['kind' => $kind, 'name' => $name, 'state' => $state, 'state_label' => $labels[$state] ?? $state, 'tone' => $tones[$state] ?? 'warn', 'reason' => $reason, 'href' => $href, 'check' => $check];
    }

    /**
     * How many mailboxes, and which are paused: for logins (state paused) or for sending. The number comes from
     * the mail domains' counts when they can be read (exact), else from the list read.
     *
     * @param list<array<string, mixed>>|null $mailDomains
     * @return array<string, mixed>|null
     */
    private static function mailboxes(UiContext $ctx, string $tenant, string $base, ?array $mailDomains): ?array
    {
        $rows = [];
        $cursor = null;
        $more = false;
        for ($page = 0; $page < self::MAILBOX_PAGES; $page++) {
            $result = $ctx->call('mailboxes.list', ['tenant' => $tenant], ['limit' => 100] + ($cursor === null ? [] : ['cursor' => $cursor]));
            if (!$result->ok()) {
                return null;
            }
            array_push($rows, ...(array) $result->body['data']);
            $cursor = $result->body['next_cursor'] ?? null;
            if ($cursor === null) {
                break;
            }
            $more = $page === self::MAILBOX_PAGES - 1;
        }
        $count = $mailDomains === null ? count($rows) : array_sum(array_map(static fn (array $d): int => (int) $d['mailbox_count'], $mailDomains));
        $paused = [];
        $sendingPaused = [];
        // the fullest mailbox against its quota (#945): only mailboxes with a quota and a known use count
        $fullest = null;
        foreach ($rows as $m) {
            $percent = is_array($m['usage'] ?? null) ? ($m['usage']['percent'] ?? null) : null;
            if (is_int($percent) && ($fullest === null || $percent > $fullest['percent'])) {
                $fullest = ['address' => (string) $m['address'], 'href' => "$base/mailboxes/" . rawurlencode((string) $m['id']), 'percent' => $percent,
                    'bytes' => (int) $m['usage']['bytes'], 'messages' => (int) $m['usage']['messages'], 'quota' => (array) $m['quota']];
            }
        }
        foreach ($rows as $m) {
            $entry = ['address' => (string) $m['address'], 'href' => "$base/mailboxes/" . rawurlencode((string) $m['id']), 'reason' => $m['sending_paused_reason'] ?? null];
            if ($m['state'] === 'paused') {
                $paused[] = $entry;
            }
            if (($m['sending_paused'] ?? false) === true) {
                $sendingPaused[] = $entry;
            }
        }
        return [
            'count' => max($count, count($rows)),
            'paused' => $paused,
            'sending_paused' => $sendingPaused,
            'fullest' => $fullest,
            'partial' => $more,
            'read' => count($rows),
            'href' => "$base/mailboxes",
            'paused_href' => "$base/mailboxes",
        ];
    }

    /** @return array{count: int, more: bool, href: string}|null */
    private static function quarantine(UiContext $ctx, string $tenant, string $base): ?array
    {
        $result = $ctx->call('quarantine.list', ['tenant' => $tenant], ['limit' => self::QUARANTINE_READ, 'state' => 'held']);
        if (!$result->ok()) {
            return null;
        }
        return ['count' => count((array) $result->body['data']), 'more' => ($result->body['next_cursor'] ?? null) !== null, 'href' => "$base/quarantine"];
    }

    /** @return array{rows: list<array<string, mixed>>, href: string}|null */
    private static function traces(UiContext $ctx, string $tenant, string $base): ?array
    {
        $result = $ctx->call('mail_traces.search', ['tenant' => $tenant], ['limit' => self::RECENT]);
        if (!$result->ok()) {
            return null;
        }
        $rows = [];
        foreach ((array) $result->body['data'] as $t) {
            $outcome = $t['outcome'] ?? null;
            $rows[] = $t + [
                'href' => "$base/mail-traces/" . rawurlencode((string) $t['trace_id']),
                'tone' => $outcome === null ? null : (self::TRACE_TONES[$outcome] ?? null),
                'outcome_label' => $outcome === null ? 'Not yet' : (MailTracePages::OUTCOME_LABELS[$outcome] ?? (string) $outcome),
            ];
        }
        return ['rows' => $rows, 'href' => "$base/mail-traces"];
    }

    /** @return array{rows: list<array<string, mixed>>, href: string}|null */
    private static function audit(UiContext $ctx, string $tenant, string $base): ?array
    {
        $result = $ctx->call('audit_events.list', [], ['tenant' => $tenant, 'limit' => self::RECENT]);
        if (!$result->ok()) {
            return null;
        }
        $rows = [];
        foreach ((array) $result->body['data'] as $e) {
            $rows[] = $e + ['href' => "$base/audit/" . rawurlencode((string) $e['id'])];
        }
        return ['rows' => $rows, 'href' => "$base/audit"];
    }

    /**
     * Get started, while the tenant is not set up: a mail domain, a mailbox, an API key, each with whether it is
     * done. Null once every step the person can see is done (or they can see none).
     *
     * @param list<array<string, mixed>>|null $mailDomains
     * @param array<string, mixed>|null $mailboxes
     * @return array{steps: list<array{key: string, label: string, text: string, done: bool, href: string}>, done: int}|null
     */
    private static function start(UiContext $ctx, string $tenant, string $base, ?array $mailDomains, ?array $mailboxes): ?array
    {
        $keys = $ctx->call('api_keys.list', ['tenant' => $tenant], ['limit' => 1]);
        $steps = [];
        if ($mailDomains !== null) {
            $steps[] = ['key' => 'mail_domain', 'label' => 'Add a mail domain', 'text' => 'The domain the mail server receives mail for, with its DNS records.', 'done' => $mailDomains !== [], 'href' => "$base/mail-domains"];
        }
        if ($mailboxes !== null) {
            $steps[] = ['key' => 'mailbox', 'label' => 'Create a mailbox', 'text' => 'An address in that domain that people log in to.', 'done' => $mailboxes['count'] > 0, 'href' => "$base/mailboxes"];
        }
        if ($keys->ok()) {
            $steps[] = ['key' => 'api_key', 'label' => 'Create an API key', 'text' => 'What your applications send mail with.', 'done' => (array) $keys->body['data'] !== [], 'href' => "$base/api-keys"];
        }
        $done = count(array_filter($steps, static fn (array $s): bool => $s['done']));
        if ($steps === [] || $done === count($steps)) {
            return null;
        }
        return ['steps' => $steps, 'done' => $done];
    }

    /**
     * The live items of a list, up to $limit, or null when the person's role may not read it.
     *
     * @return list<array<string, mixed>>|null
     */
    private static function all(UiContext $ctx, string $operation, string $tenant, int $limit): ?array
    {
        $result = $ctx->call($operation, ['tenant' => $tenant], ['limit' => $limit]);
        return self::listOf($result);
    }

    /** @return list<array<string, mixed>>|null */
    private static function listOf(ApiResult $result): ?array
    {
        return $result->ok() ? array_values((array) $result->body['data']) : null;
    }
}
