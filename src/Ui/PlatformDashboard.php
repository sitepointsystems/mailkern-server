<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Ui;

use Mailkern\Domains\DomainState;
use Mailkern\Kernel\Clock;
use Mailkern\SesConnections\ConnectionState;
use Mailkern\Usage\UsageRecorder;

/**
 * The figures of the platform dashboard (work item #739, slice 4 of #719), for operators: the tenants by status;
 * the messages sent today and over the last 14 days, as bars, with what became of them; the tenants near their
 * daily limit; the tenants with a failing sending domain, mail domain or SES connection; the time since the last
 * feedback event, so a silent feedback pipeline shows; and the open items worth a look (feedback events that
 * failed or matched nothing, open notices, mail held by a limit). Everything is read through the API as the
 * signed-in operator; nothing new is collected or stored. The checks that go tenant by tenant read at most SCAN
 * live tenants and say so when there are more. Their result (the limits, the health and the open notices, about five
 * API calls a tenant) is kept for a minute (work item #961, PlatformScanCache) and shown with its age; the rest is
 * read at every load.
 */
final class PlatformDashboard
{
    /** Live tenants read tenant by tenant for the limit and health checks. */
    public const int SCAN = 200;
    /** Tenants counted per state (pages of 100) before the count says "or more". */
    private const int COUNT_PAGES = 20;
    /** A tenant is near its limit from this share of it. */
    public const int NEAR_PERCENT = 80;
    /** Tenants listed in a tile before "and N more". */
    private const int SHOWN = 6;
    /** Feedback events counted per state before the tile says "100 or more". */
    private const int EVENTS_READ = 100;
    /** The last feedback event is late when it is older than this while mail went out (seconds). */
    public const int FEEDBACK_LATE = 6 * 3600;
    public const int FEEDBACK_SILENT = 24 * 3600;

    /** @return array<string, mixed> */
    public static function build(UiContext $ctx, Clock $clock, ?PlatformScanCache $cache = null): array
    {
        [$live, $liveMore] = self::tenants($ctx, 'active');
        [$deleted, $deletedMore] = self::tenants($ctx, 'deleted');
        $active = array_values(array_filter($live, static fn (array $t): bool => $t['status'] === 'active'));
        $sending = self::sending($ctx);
        $scanned = array_slice($live, 0, self::SCAN);
        $scan = self::scan($ctx, $clock, $cache, $scanned);
        $limits = $scan['limits'];
        $health = $scan['health'];
        $feedback = self::feedback($ctx, $clock, $sending);
        $scanner = self::scanner($ctx);
        return [
            'tenants' => [
                'active' => count($active),
                'suspended' => count($live) - count($active),
                'deleted' => count($deleted),
                'more' => $liveMore,
                'deleted_more' => $deletedMore,
                'href' => '/tenants',
                'deleted_href' => '/tenants?state=deleted',
            ],
            'sending' => $sending,
            'limits' => $limits,
            'health' => $health,
            'feedback' => $feedback,
            'scanner' => $scanner,
            'attention' => self::attention($ctx, $scan['notices'], $limits, $health, $feedback, $scanner),
            'scan' => ['read' => count($scanned), 'partial' => count($live) > self::SCAN || $liveMore, 'age' => $scan['age']],
        ];
    }

    /**
     * The checks that go tenant by tenant: the tenants near their limit, those with a failing domain or connection,
     * and the open notices. Kept for PlatformScanCache::TTL under the operator and a digest of the scanned tenants
     * as listed (so a tenant created, deleted or changed starts a new scan); age is how old the figures shown are, in
     * seconds by the app's clock, null when they were read for this page.
     *
     * @param list<array<string, mixed>> $scanned
     * @return array{limits: array<string, mixed>, health: array<string, mixed>, notices: list<array<string, mixed>>, age: ?int}
     */
    private static function scan(UiContext $ctx, Clock $clock, ?PlatformScanCache $cache, array $scanned): array
    {
        $now = $clock->now()->getTimestamp();
        $key = $ctx->user->id . ':' . hash('sha256', json_encode($scanned, JSON_THROW_ON_ERROR));
        $kept = $cache?->get($key);
        if ($kept !== null && is_int($kept['at'] ?? null) && $now >= $kept['at'] && $now - $kept['at'] < PlatformScanCache::TTL
            && is_array($kept['limits'] ?? null) && is_array($kept['health'] ?? null) && is_array($kept['notices'] ?? null)) {
            return ['limits' => $kept['limits'], 'health' => $kept['health'], 'notices' => array_values($kept['notices']), 'age' => $now - $kept['at']];
        }
        $scan = [
            'limits' => self::nearLimit($ctx, array_values(array_filter($scanned, static fn (array $t): bool => $t['status'] === 'active'))),
            'health' => self::health($ctx, $scanned),
            'notices' => self::notices($ctx, $scanned),
        ];
        $cache?->put($key, $scan + ['at' => $now]);
        return $scan + ['age' => null];
    }

    /**
     * The open notices of each tenant, as items of "Worth a look".
     *
     * @param list<array<string, mixed>> $tenants
     * @return list<array<string, mixed>>
     */
    private static function notices(UiContext $ctx, array $tenants): array
    {
        $items = [];
        foreach ($tenants as $t) {
            $r = $ctx->call('notices.list', ['tenant' => (string) $t['id']], ['state' => 'open', 'limit' => 100]);
            if ($r->ok() && (array) $r->body['data'] !== []) {
                $n = count((array) $r->body['data']);
                $items[] = ['key' => 'notices', 'tone' => 'warn', 'label' => ($n === 1 ? 'open notice for ' : 'open notices for ') . $t['name'], 'count' => $n, 'more' => ($r->body['next_cursor'] ?? null) !== null, 'href' => '/tenants/' . rawurlencode((string) $t['id'])];
            }
        }
        return $items;
    }

    /**
     * Every tenant in a list state (active: live, whatever their status; deleted), up to COUNT_PAGES pages.
     *
     * @return array{0: list<array<string, mixed>>, 1: bool} the tenants and whether there are more
     */
    private static function tenants(UiContext $ctx, string $state): array
    {
        $rows = [];
        $cursor = null;
        for ($page = 0; $page < self::COUNT_PAGES; $page++) {
            $result = $ctx->call('tenants.list', [], ['state' => $state, 'limit' => 100] + ($cursor === null ? [] : ['cursor' => $cursor]));
            if (!$result->ok()) {
                break;
            }
            array_push($rows, ...array_values((array) $result->body['data']));
            $cursor = $result->body['next_cursor'] ?? null;
            if ($cursor === null) {
                return [$rows, false];
            }
        }
        return [$rows, $cursor !== null];
    }

    /**
     * Messages SES accepted for every tenant, today and per day for the last 14 days (UTC, by the API's clock), and
     * what became of the 14 days' messages. One small read per day: each report's totals are exact, whatever the
     * number of tenants.
     *
     * @return array<string, mixed>|null
     */
    private static function sending(UiContext $ctx): ?array
    {
        $range = $ctx->call('usage.list', [], ['limit' => 1]);
        if (!$range->ok()) {
            return null;
        }
        $today = new \DateTimeImmutable((string) $range->body['to'], new \DateTimeZone('UTC'));
        $from = $today->modify('-' . (TenantDashboard::DAYS - 1) . ' days')->format('Y-m-d');
        $retained = (string) $range->body['retained_since'];
        $sent = [];
        for ($i = TenantDashboard::DAYS - 1; $i >= 0; $i--) {
            $day = $today->modify("-$i day")->format('Y-m-d');
            if ($day < $retained) {
                $sent[$day] = null;
                continue;
            }
            $r = $ctx->call('usage.list', [], ['from' => $day, 'to' => $day, 'metric' => UsageRecorder::ACCEPTED, 'limit' => 1]);
            $sent[$day] = $r->ok() ? (int) ($r->body['totals'][UsageRecorder::ACCEPTED] ?? 0) : null;
        }
        $all = $ctx->call('usage.list', [], ['from' => max($from, $retained), 'to' => $today->format('Y-m-d'), 'limit' => 1]);
        $totals = $all->ok() ? (array) $all->body['totals'] : [];
        $accepted = (int) ($totals[UsageRecorder::ACCEPTED] ?? 0);
        $share = static fn (int $n): ?string => $accepted === 0 ? null : TenantDashboard::percent($n * 100 / $accepted);
        $shares = [];
        foreach ([[UsageRecorder::DELIVERED, 'delivered', 'Delivered', 'ok'], [UsageRecorder::BOUNCED, 'bounced', 'Bounced', 'warn'], [UsageRecorder::COMPLAINED, 'complained', 'Complaints', 'bad']] as [$metric, $key, $label, $tone]) {
            $n = (int) ($totals[$metric] ?? 0);
            $shares[] = ['key' => $key, 'label' => $label, 'count' => $n, 'percent' => $share($n), 'tone' => $tone];
        }
        return [
            'today' => (int) ($sent[$today->format('Y-m-d')] ?? 0),
            'bars' => TenantDashboard::bars($sent),
            'accepted' => $accepted,
            'shares' => $shares,
            'href' => '/usage',
        ];
    }

    /**
     * Active tenants with a daily limit that have used NEAR_PERCENT of it today, or have mail held by it; fullest
     * first. The figure is the one the tenant's own pages show (a parent's limit counts its children's mail too).
     *
     * @param list<array<string, mixed>> $tenants
     * @return array<string, mixed>
     */
    private static function nearLimit(UiContext $ctx, array $tenants): array
    {
        $rows = [];
        $limited = 0;
        foreach ($tenants as $t) {
            if (($t['limits']['daily_messages'] ?? null) === null) {
                continue;
            }
            $limited++;
            $result = $ctx->call('usage.list', [], ['tenant' => (string) $t['id'], 'metric' => UsageRecorder::ACCEPTED, 'limit' => 1]);
            $today = $result->ok() ? ($result->body['today'] ?? null) : null;
            if (!is_array($today) || $today['daily_messages_limit'] === null) {
                continue;
            }
            $limit = (int) $today['daily_messages_limit'];
            $counted = (int) $today['messages_counted'];
            $held = (int) $today['held_by_limit'];
            $percent = $limit === 0 ? 100 : (int) min(100, floor($counted * 100 / $limit));
            if ($percent < self::NEAR_PERCENT && $held === 0) {
                continue;
            }
            $rows[] = [
                'id' => (string) $t['id'], 'name' => (string) $t['name'], 'counted' => $counted, 'limit' => $limit, 'percent' => $percent, 'held' => $held,
                'tone' => $percent >= 100 || $held > 0 ? 'bad' : 'warn',
                'href' => '/tenants/' . rawurlencode((string) $t['id']) . '/usage',
            ];
        }
        usort($rows, static fn (array $a, array $b): int => [$b['held'] > 0, $b['percent'], $a['name']] <=> [$a['held'] > 0, $a['percent'], $b['name']]);
        return ['rows' => array_slice($rows, 0, self::SHOWN), 'count' => count($rows), 'more' => max(0, count($rows) - self::SHOWN), 'limited' => $limited, 'href' => '/usage'];
    }

    /**
     * Live tenants with a sending domain, mail domain or SES connection in a failing state (bad), and those with
     * one that only needs a look (warn): pending, not yet checked, in the sandbox.
     *
     * @param list<array<string, mixed>> $tenants
     * @return array<string, mixed>
     */
    private static function health(UiContext $ctx, array $tenants): array
    {
        $failing = [];
        $look = 0;
        foreach ($tenants as $t) {
            $id = (string) $t['id'];
            $base = '/tenants/' . rawurlencode($id);
            $bad = [];
            $warn = false;
            $lists = [
                ['ses_connections.list', 'SES connection', 'name', 'state', TenantDashboard::CONNECTION_TONES, ConnectionState::LABELS, '/ses-connections/'],
                ['domains.list', 'Sending domain', 'domain', 'state', TenantDashboard::DOMAIN_TONES, DomainState::LABELS, '/domains/'],
                ['mail_domains.list', 'Mail domain', 'domain', 'dns_status', TenantDashboard::MAIL_DOMAIN_TONES, MailDomainPages::DNS_STATUS_LABELS, '/mail-domains/'],
            ];
            foreach ($lists as [$op, $kind, $nameKey, $stateKey, $tones, $labels, $path]) {
                $result = $ctx->call($op, ['tenant' => $id], ['limit' => 100]);
                if (!$result->ok()) {
                    continue;
                }
                foreach ((array) $result->body['data'] as $item) {
                    $state = (string) $item[$stateKey];
                    $tone = $tones[$state] ?? 'warn';
                    if ($tone === 'bad') {
                        $bad[] = ['kind' => $kind, 'name' => (string) $item[$nameKey], 'state_label' => $labels[$state] ?? $state, 'href' => $base . $path . rawurlencode((string) $item['id'])];
                    } elseif ($tone === 'warn') {
                        $warn = true;
                    }
                }
            }
            if ($bad !== []) {
                $failing[] = ['id' => $id, 'name' => (string) $t['name'], 'items' => $bad, 'href' => $base];
            } elseif ($warn) {
                $look++;
            }
        }
        usort($failing, static fn (array $a, array $b): int => [count($b['items']), $a['name']] <=> [count($a['items']), $b['name']]);
        return ['rows' => array_slice($failing, 0, self::SHOWN), 'count' => count($failing), 'more' => max(0, count($failing) - self::SHOWN), 'look' => $look, 'href' => '/tenants'];
    }

    /**
     * The time since the newest feedback event (SNS notification) arrived. Late when it is older than
     * FEEDBACK_LATE while mail went out today; silent when older than FEEDBACK_SILENT while mail went out in the
     * last two days, or when mail went out and none ever came.
     *
     * @param array<string, mixed>|null $sending
     * @return array<string, mixed>|null
     */
    private static function feedback(UiContext $ctx, Clock $clock, ?array $sending): ?array
    {
        $result = $ctx->call('raw_events.list', [], ['limit' => 1]);
        if (!$result->ok()) {
            return null;
        }
        $last = ((array) $result->body['data'])[0] ?? null;
        $days = $sending === null ? [] : $sending['bars']['days'];
        $sentToday = (int) (($days[count($days) - 1]['count'] ?? 0));
        $sentRecently = $sentToday + (int) (($days[count($days) - 2]['count'] ?? 0));
        $sent14 = $sending === null ? 0 : (int) $sending['accepted'];
        if ($last === null) {
            return [
                'at' => null, 'seconds' => null, 'ago' => null,
                'tone' => $sent14 > 0 ? 'bad' : 'ok',
                'words' => $sent14 > 0
                    ? 'Mail went out, yet no feedback event ever arrived: check the SES connections\' feedback set-up.'
                    : 'No feedback event yet. They arrive once mail goes out through SES.',
                'href' => '/raw-events',
            ];
        }
        $at = new \DateTimeImmutable((string) $last['received_at']);
        $seconds = max(0, $clock->now()->getTimestamp() - $at->getTimestamp());
        $tone = 'ok';
        $words = 'Feedback from SES is arriving.';
        if ($seconds > self::FEEDBACK_SILENT && $sentRecently > 0) {
            $tone = 'bad';
            $words = 'Mail went out, but no feedback event arrived for over a day: the feedback pipeline may be silent.';
        } elseif ($seconds > self::FEEDBACK_LATE && $sentToday > 0) {
            $tone = 'warn';
            $words = 'Mail went out today, but the last feedback event is some hours old.';
        } elseif ($sentRecently === 0) {
            $words = 'No mail went out in the last two days, so none is expected.';
        }
        return ['at' => (string) $last['received_at'], 'seconds' => $seconds, 'ago' => self::ago($seconds), 'tone' => $tone, 'words' => $words, 'href' => '/raw-events/' . rawurlencode((string) $last['id']), 'list_href' => '/raw-events'];
    }

    /**
     * The virus scanner (docs/VIRUS-SCANNING.md sections 5 and 8, slice V5) as the mail server sees it
     * (virus_scanner.get): working, with its engine and the age of its signatures; away; or not there. Its warnings,
     * signatures over two days old and away for over five minutes, are bad: under the default policy scanned mail
     * waits while the scanner is away. Null when it cannot be read; without a scanner on the platform the tile says so.
     *
     * @return array{state: string, tone: string, label: string, engine: ?string, signatures: ?string, age: ?string, words: string, warnings: list<string>}|null
     */
    private static function scanner(UiContext $ctx): ?array
    {
        $r = $ctx->call('virus_scanner.get');
        if (!$r->ok()) {
            return null;
        }
        $s = (array) $r->body;
        $warnings = array_values(array_map('strval', (array) ($s['warnings'] ?? [])));
        $state = (string) ($s['state'] ?? 'unknown');
        $age = is_int($s['signatures_age_seconds'] ?? null) ? 'signatures ' . self::ago((int) $s['signatures_age_seconds']) : null;
        [$tone, $label, $words] = match (true) {
            ($s['available'] ?? null) === null => ['warn', 'Not known', 'The mail server could not be asked about its scanner.'],
            $state === 'off' => ['ok', 'Not set up', 'The mail server has no virus scanner (MK_MAIL_SCAN_ADDR), so nothing is scanned.'],
            in_array('scan_unreachable', $warnings, true) => ['bad', 'Away', 'The mail server has not reached its scanner for over five minutes. Scanned mail gets each tenant\'s choice for an absent scanner: by default it waits at the sender.'],
            $state === 'unreachable' => ['warn', 'Away', 'The mail server cannot reach its scanner just now.'],
            in_array('scan_signatures_stale', $warnings, true) => ['bad', 'Working', 'The signatures are more than two days old: check that freshclam reaches its mirror.'],
            $state === 'ok' => ['ok', 'Working', 'The scanner answers and its signatures are current.'],
            default => ['warn', 'Not known', 'The mail server has not asked its scanner yet.'],
        };
        return [
            'state' => $state, 'tone' => $tone, 'label' => $label,
            'engine' => is_string($s['engine'] ?? null) ? $s['engine'] : null,
            'signatures' => is_string($s['signatures'] ?? null) ? $s['signatures'] : null,
            'age' => $age === null ? null : str_replace(' ago', ' old', $age),
            'words' => $words, 'warnings' => $warnings,
        ];
    }

    /** A duration in its largest whole unit: "just now", "5 minutes", "3 hours", "2 days". */
    public static function ago(int $seconds): string
    {
        $unit = static fn (int $n, string $one): string => $n . ' ' . $one . ($n === 1 ? '' : 's');
        return match (true) {
            $seconds < 60 => 'just now',
            $seconds < 3600 => $unit(intdiv($seconds, 60), 'minute') . ' ago',
            $seconds < 2 * 86400 => $unit(intdiv($seconds, 3600), 'hour') . ' ago',
            default => $unit(intdiv($seconds, 86400), 'day') . ' ago',
        };
    }

    /**
     * The mail server's backup, its copy off the server (#1720) and the restore check, each when it needs a look
     * (platform_backups.get, #1724), as items of "Worth a look"; a single one when the mail server's record cannot be read.
     *
     * @return list<array{key: string, tone: string, label: string, count: ?int, more: bool, href: string}>
     */
    private static function backups(UiContext $ctx): array
    {
        $r = $ctx->call('platform_backups.get');
        if (!$r->ok()) {
            return [];
        }
        $labels = [
            'backup' => [
                'late' => 'The mail server\'s backup is late',
                'failed' => 'The mail server\'s last backup did not cover every tenant',
                'never_run' => 'The mail server has no recorded backup',
                'unknown' => 'How the mail server\'s backups go is not known',
            ],
            'offsite_copy' => [
                'late' => 'The backup in the last off-site copy is old',
                'failed' => 'The last off-site copy of the backups failed',
                'no_backup' => 'The last off-site copy holds no complete backup',
                'not_reported' => 'Whether the backups are copied off the server is not reported',
                'unreadable' => 'The report of the off-site copy cannot be read',
            ],
            'restore_check' => [
                'late' => 'No restore check of a backup has passed for over a month',
                'failed' => 'The last restore check of a backup failed',
                'never_run' => 'No backup has had a restore check yet',
            ],
        ];
        $items = [];
        foreach ($labels as $part => $byState) {
            $p = (array) $r->body[$part];
            if ($p['level'] !== 'ok' && isset($byState[$p['state']])) {
                $items[] = ['key' => $part, 'tone' => PlatformBackupPages::TONES[$p['level']], 'label' => $byState[$p['state']], 'count' => null, 'more' => false, 'href' => PlatformBackupPages::BASE];
            }
        }
        return $items;
    }

    /**
     * Open items worth a look, worst first, each linked to where it is dealt with: feedback events that failed or
     * matched no message, a late or failed backup, off-site copy or restore check, open notices per tenant, tenants with mail held by their limit, a silent feedback
     * pipeline and failing domains or connections. An empty list means nothing waits.
     *
     * @param list<array<string, mixed>> $notices
     * @param array<string, mixed> $limits
     * @param array<string, mixed> $health
     * @param array<string, mixed>|null $feedback
     * @param array<string, mixed>|null $scanner
     * @return list<array{key: string, tone: string, label: string, count: ?int, more: bool, href: string}>
     */
    private static function attention(UiContext $ctx, array $notices, array $limits, array $health, ?array $feedback, ?array $scanner = null): array
    {
        $items = [];
        if ($feedback !== null && $feedback['tone'] !== 'ok') {
            $items[] = ['key' => 'feedback', 'tone' => $feedback['tone'], 'label' => 'Feedback events are not arriving', 'count' => null, 'more' => false, 'href' => '/raw-events'];
        }
        // the virus scanner's warnings (V5): signatures over two days old, away for over five minutes
        foreach (['scan_unreachable' => 'The virus scanner has been away for over five minutes', 'scan_signatures_stale' => 'The virus scanner\'s signatures are more than two days old'] as $warning => $label) {
            if ($scanner !== null && in_array($warning, $scanner['warnings'], true)) {
                $items[] = ['key' => $warning, 'tone' => 'bad', 'label' => $label, 'count' => null, 'more' => false, 'href' => '#dash-scanner'];
            }
        }
        array_push($items, ...self::backups($ctx));
        foreach (['failed' => ['bad', 'feedback event failed to process', 'feedback events failed to process'], 'unmatched' => ['warn', 'feedback event matched no message', 'feedback events matched no message']] as $state => [$tone, $one, $many]) {
            $r = $ctx->call('raw_events.list', [], ['state' => $state, 'limit' => self::EVENTS_READ]);
            if ($r->ok() && (array) $r->body['data'] !== []) {
                $n = count((array) $r->body['data']);
                $more = ($r->body['next_cursor'] ?? null) !== null;
                $items[] = ['key' => "events_$state", 'tone' => $tone, 'label' => ($n === 1 && !$more ? $one : $many), 'count' => $n, 'more' => $more, 'href' => '/raw-events?state=' . $state];
            }
        }
        // erasures from the mail server's store that wait over an hour (#1571): mk-mail away, a hold, or not set
        $late = $ctx->call('mail_store_erasures.late');
        if ($late->ok() && (int) ($late->body['late'] ?? 0) > 0) {
            $n = (int) $late->body['late'];
            $items[] = ['key' => 'erasures_late', 'tone' => 'warn', 'label' => $n === 1 ? 'erasure from the mail server has waited over an hour' : 'erasures from the mail server have waited over an hour', 'count' => $n, 'more' => false, 'href' => '/audit'];
        }
        if ($health['count'] > 0) {
            $items[] = ['key' => 'failing', 'tone' => 'bad', 'label' => $health['count'] === 1 ? 'tenant with a failing domain or connection' : 'tenants with a failing domain or connection', 'count' => $health['count'], 'more' => false, 'href' => '#dash-health'];
        }
        $held = array_values(array_filter($limits['rows'], static fn (array $t): bool => $t['held'] > 0));
        foreach ($held as $t) {
            $items[] = ['key' => 'held', 'tone' => 'bad', 'label' => 'messages held by the daily limit of ' . $t['name'], 'count' => $t['held'], 'more' => false, 'href' => '/tenants/' . rawurlencode($t['id']) . '/messages?message_state=queued'];
        }
        array_push($items, ...$notices);
        $order = ['bad' => 0, 'warn' => 1, 'ok' => 2];
        $keys = array_keys($items);
        usort($keys, static fn (int $a, int $b): int => [$order[$items[$a]['tone']], $a] <=> [$order[$items[$b]['tone']], $b]);
        return array_map(static fn (int $i): array => $items[$i], $keys);
    }
}
