<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\Connection;
use Mailkern\Db\Page;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Shared\Crypto\Encryptor;
use Mailkern\Shared\Crypto\LookupHasher;
use Mailkern\Usage\UsageRecorder;

/**
 * The mail trace in the control plane (M1.13, work item #415; docs/MAILSERVER.md, section 3; migration 0025).
 *
 * - **Ingestion** (ingest, from POST /internal/v1/trace-events): each event mk-mail sends is checked as mk-mail's own
 *   reader checks it (mailserver/internal/trace) and kept in mail_connection_events, once per (trace_id, seq). Then
 *   every message the batch touched is copied, with its connection's events, into mail_trace_events for each tenant
 *   it reaches (see tenantOf), and its own rows leave the platform table. A repeated batch adds nothing.
 * - **Reading** (search, get): one tenant's rows only. Addresses are found by their keyed hash and shown decrypted;
 *   the data is what mk-mail sent, which never holds an address or a message body.
 *
 * Nothing here edits or deletes a row of mail_trace_events: it is append-only, and only the retention job's one
 * deleting path does, after the tenant's trace_days.
 */
final class MailTrace
{
    public const int MAX_EVENTS = 500;
    public const int MAX_BODY = 1_048_576;
    public const int MAX_DATA = 16_384;

    /** The events of section 3 that mk-mail records (mailserver/internal/trace). */
    public const array EVENTS = [
        'connected', 'tls', 'helo', 'auth', 'mail_from', 'spf', 'rcpt', 'data_received', 'dkim', 'dmarc', 'virus_verdict', 'spam_verdict',
        'accepted', 'rejected', 'stored', 'quarantined', 'submitted', 'outbound_handed', 'flagged_spam', 'flagged_ham',
        // a copy never delivered: its mailbox was erased after the message was accepted for it (#1570)
        'discarded',
        // a copy that waited past its deadline in the inbound spool, and its sender's notification (#1547)
        'bounced',
        // the connect-time checks on port 25 (#1554): the client's reverse DNS, and the blocklists' answers
        'rdns', 'dnsbl',
        // the outbound spool while the sending path does not answer (#1553): waiting, refused once handed over, expired
        'outbound_spooled', 'outbound_refused_later', 'outbound_expired',
        // a copy sent on to its mailbox's outside address (#1755)
        'forward_queued', 'forward_sent', 'forward_waiting', 'forward_failed', 'forward_skipped',
    ];

    /** The reverse DNS results (#1554): pass and mismatch (forward-confirmed or not), none, temperror. */
    public const array RDNS_RESULTS = ['pass', 'mismatch', 'none', 'temperror'];

    /** What the blocklists' answers led to (#1554). */
    public const array DNSBL_ACTIONS = ['none', 'log', 'score', 'reject'];

    /** A user's Junk and Not-junk actions (M6.2): the learning filter's training signal, about one mailbox's copy. */
    private const array FLAGGED = ['flagged_spam', 'flagged_ham'];

    /** The outcomes a search can ask for; virus (V5): a virus was found in the message, received or sent. */
    public const array OUTCOMES = ['accepted', 'rejected', 'tag', 'quarantine', 'virus'];

    private const string TRACE_ID = '/^tr_[A-Z2-7]{26}(?:\.[1-9][0-9]{0,8})?$/';
    private const string MESSAGE_TRACE_ID = '/^tr_[A-Z2-7]{26}\.[1-9][0-9]{0,8}$/';
    private const string TOKEN = '/^[\x21\x23-\x3b\x3d\x3f-\x5b\x5d-\x7e]*$/'; // printable, no space, quote, <, > or \
    private const array FIELDS = ['trace_id', 'seq', 'at', 'event', 'tenant', 'address', 'data'];

    public function __construct(
        private readonly Connection $db,
        private readonly MailDirectory $directory,
        private readonly LookupHasher $hasher,
        private readonly Encryptor $encryptor,
        private readonly Clock $clock,
        private readonly ?UsageRecorder $usage = null,
        /** @var ?\Closure(list<int>): void told, after a batch is kept, which tenants got new held copies (#1549) */
        private readonly ?\Closure $onHeld = null,
    ) {
    }

    /**
     * Keeps a batch of events and copies what it can to the tenants. An event that is not valid is skipped and
     * counted, never the batch: mk-mail would post it again for ever.
     *
     * @param list<mixed> $events decoded as objects (\stdClass), as mk-mail sent them
     * @return array{accepted: int, skipped: int}
     */
    public function ingest(array $events): array
    {
        if (count($events) > self::MAX_EVENTS) {
            throw Failure::field('/events', 'max_items', 'At most ' . self::MAX_EVENTS . ' events a call.');
        }
        $rows = [];
        $skipped = 0;
        $tenants = [];
        $mailboxes = [];
        $holds = [];
        foreach ($events as $e) {
            $row = $this->row($e, $tenants, $mailboxes, $holds);
            if ($row === null) {
                $skipped++;
                continue;
            }
            $rows[] = $row;
        }
        $received = $this->db->format($this->clock->now());
        $heldTenants = [];
        $this->db->transaction(function () use ($rows, $received, &$heldTenants): void {
            foreach ($rows as $row) {
                $this->db->execute(
                    'INSERT IGNORE INTO mail_connection_events (trace_id, seq, at, event, tenant_hint, address_hmac, address_enc, message_id, outcome, data, received_at)'
                    . ' VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)',
                    [$row['trace_id'], $row['seq'], $row['at'], $row['event'], $row['tenant_hint'], $row['address_hmac'], $row['address_enc'], $row['message_id'], $row['outcome'], $row['data'], $received],
                );
                if ($row['held'] !== null) {
                    // once per held copy: a repeated event (mk-mail posts again after an outage) changes nothing
                    $h = $row['held'];
                    // verdict says why it is held (V5): quarantine for the spam policy or a block rule, virus for a virus
                    $added = $this->db->execute(
                        'INSERT IGNORE INTO mail_quarantine (public_id, tenant_id, mailbox_id, trace_id, seq, blob_id, size, verdict, held_at, state)'
                        . " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'held')",
                        [Ids::make(QuarantineService::PREFIX, $this->clock->now()), $h['tenant_id'], $h['mailbox_id'], $row['trace_id'], $row['seq'], $h['blob_id'], $h['size'], $h['verdict'], $row['at']],
                    );
                    if ($added > 0) {
                        $heldTenants[$h['tenant_id']] = true;
                    }
                }
            }
            $messages = [];
            $connections = [];
            foreach ($rows as $row) {
                $connections[self::connectionOf($row['trace_id'])] = true;
                if (preg_match(self::MESSAGE_TRACE_ID, $row['trace_id']) === 1) {
                    $messages[$row['trace_id']] = true;
                }
            }
            foreach (array_keys($messages) as $message) {
                $this->attribute((string) $message);
            }
            foreach (array_keys($connections) as $connection) {
                $this->attributeConnection((string) $connection);
            }
        });
        if ($heldTenants !== [] && $this->onHeld !== null) {
            ($this->onHeld)(array_keys($heldTenants)); // #1549: their quarantine is trimmed to its cap, after this answer's batch is kept
        }
        return ['accepted' => count($rows), 'skipped' => $skipped];
    }

    /**
     * One event as a row, or null when it is not valid.
     *
     * @param array<string, ?int> $tenants cache: tenant public or store id => tenant id
     * @param array<string, ?string> $mailboxes cache: tenant id and store id => mailbox public id
     * @param array<string, true> $holds the batch's copies so far: "tenant id, space, message trace id"
     * @return array{trace_id: string, seq: int, at: string, event: string, tenant_hint: ?int, address_hmac: ?string, address_enc: ?string, message_id: ?string, outcome: ?string, data: string, held: ?array{tenant_id: int, mailbox_id: int, blob_id: string, size: int, verdict: string}}|null
     */
    private function row(mixed $e, array &$tenants, array &$mailboxes, array &$holds): ?array
    {
        if (!$e instanceof \stdClass || array_diff(array_keys(get_object_vars($e)), self::FIELDS) !== []) {
            return null;
        }
        $trace = $e->trace_id ?? null;
        $seq = $e->seq ?? null;
        $at = $e->at ?? null;
        $event = $e->event ?? null;
        $tenant = $e->tenant ?? '';
        $address = $e->address ?? '';
        $data = $e->data ?? null;
        if (!is_string($trace) || preg_match(self::TRACE_ID, $trace) !== 1 || !is_int($seq) || $seq < 1 || $seq > 4294967295
            || !is_string($event) || !in_array($event, self::EVENTS, true) || !is_string($tenant) || strlen($tenant) > 64
            || preg_match(self::TOKEN, $tenant) !== 1 || !is_string($address) || strlen($address) > 320 || preg_match(self::TOKEN, $address) !== 1
            || !$data instanceof \stdClass) {
            return null;
        }
        $time = is_string($at) ? self::time($at) : null;
        if ($time === null) {
            return null;
        }
        $tenantHint = $tenant === '' ? null : $this->tenantId($tenant, $tenants);
        if ($event === 'rcpt' && $address !== '' && ($data->code ?? null) === 250) {
            $tenantHint = $this->directory->mailbox($address)?->tenantId;
        }
        $held = null;
        if ($event === 'quarantined' && $tenantHint !== null && is_string($data->mailbox ?? null) && is_string($data->blob ?? null)
            && preg_match('/^[0-9a-f]{32}$/', $data->blob) === 1 && is_int($data->blob_size ?? null) && $data->blob_size >= 0
            && in_array($data->verdict ?? null, ['quarantine'], true)) {
            // the quarantine list (M1.11 part 3): the held copy, by its mailbox's row and blob id
            $mailboxId = $this->db->value('SELECT id FROM mailboxes WHERE tenant_id = ? AND store_id = ?', [$tenantHint, $data->mailbox]);
            if ($mailboxId !== null) {
                $held = [
                    'tenant_id' => $tenantHint, 'mailbox_id' => (int) $mailboxId, 'blob_id' => $data->blob, 'size' => $data->blob_size,
                    'verdict' => ($data->reason ?? null) === 'virus' ? QuarantineService::VERDICT_VIRUS : QuarantineService::VERDICT_SPAM,
                ];
            }
        }
        if (in_array($event, self::FLAGGED, true)) {
            // A Junk action names its tenant, and goes into a message's trace only when that tenant already holds
            // the message: its trace id comes from the message's own header, and a message a user put in their
            // mailbox could name another tenant's trace. Copying that trace to them would leak it.
            if ($tenantHint === null) {
                return null;
            }
            if (preg_match(self::MESSAGE_TRACE_ID, $trace) === 1 && !isset($holds["$tenantHint $trace"])
                && $this->db->value('SELECT 1 FROM mail_trace_events WHERE tenant_id = ? AND trace_id = ? LIMIT 1', [$tenantHint, $trace]) === null
                && $this->db->value('SELECT 1 FROM mail_connection_events WHERE tenant_hint = ? AND trace_id = ? AND event IN (\'stored\', \'quarantined\') LIMIT 1', [$tenantHint, $trace]) === null) {
                return null;
            }
        }
        if (in_array($event, ['stored', 'quarantined'], true) && $tenantHint !== null) {
            $holds["$tenantHint $trace"] = true; // a Junk action later in this batch finds it
        }
        if (in_array($event, ['rdns', 'dnsbl', 'helo'], true)) {
            $data = self::connectCheck($event, $data);
            if ($data === null) {
                return null;
            }
        }
        if (in_array($event, ['stored', 'quarantined', ...self::FLAGGED], true) && $tenantHint !== null && is_string($data->mailbox ?? null)) {
            // mk-mail names the mailbox by its store id; the trace shows its public id, or nothing once it is gone
            $key = $tenantHint . ':' . $data->mailbox;
            $mailboxes[$key] ??= $this->db->value('SELECT public_id FROM mailboxes WHERE tenant_id = ? AND store_id = ?', [$tenantHint, $data->mailbox]);
            $data->mailbox = $mailboxes[$key];
        }
        $json = json_encode($data, JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE | JSON_PRESERVE_ZERO_FRACTION);
        if ($json === false || strlen($json) > self::MAX_DATA) {
            return null;
        }
        $messageId = $event === 'spam_verdict' && is_string($data->message_id ?? null) && strlen($data->message_id) <= 255 ? $data->message_id : null;
        $outcome = match (true) {
            $event === 'accepted', $event === 'rejected' => $event,
            // with mixed policies (M1.11 part 2) the shared verdict says the strictest; each copy says its own
            $event === 'spam_verdict' && ($data->mixed_policies ?? false) !== true && in_array($data->outcome ?? null, ['tag', 'quarantine'], true) => (string) $data->outcome,
            in_array($event, ['stored', 'quarantined'], true) && in_array($data->verdict ?? null, ['tag', 'quarantine'], true) => (string) $data->verdict,
            // a virus found (docs/VIRUS-SCANNING.md, section 8): a sent one is counted on its mailbox (virusOutbound)
            $event === 'virus_verdict' && ($data->result ?? null) === 'infected' => 'virus',
            default => null,
        };
        $canonical = strtolower($address);
        return [
            'trace_id' => $trace,
            'seq' => $seq,
            'at' => $time->format('Y-m-d H:i:s.u'),
            'event' => $event,
            'tenant_hint' => $tenantHint,
            'address_hmac' => $address === '' ? null : $this->hasher->email($canonical),
            'address_enc' => $address === '' ? null : $this->encryptor->encrypt($canonical, self::context($trace, $seq)),
            'message_id' => $messageId,
            'outcome' => $outcome,
            'data' => $json,
            'held' => $held,
        ];
    }

    /** @param array<string, ?int> $cache */
    private function tenantId(string $id, array &$cache): ?int
    {
        if (!array_key_exists($id, $cache)) {
            $found = $this->db->value('SELECT id FROM tenants WHERE public_id = ? OR mail_store_id = ? ORDER BY id LIMIT 1', [$id, $id]);
            $cache[$id] = $found === null ? null : (int) $found;
        }
        return $cache[$id];
    }

    /**
     * Copies a message's events and its connection's to every tenant it reaches: the tenants its own events name,
     * and those that already hold it. Then its rows leave the platform table.
     */
    private function attribute(string $message): void
    {
        $tenants = $this->tenantsOf($message);
        if ($tenants === []) {
            return; // it reached no tenant (yet): it stays the platform's
        }
        $connection = self::connectionOf($message);
        $scans = $this->usage === null ? [] : $this->db->rows("SELECT tenant_hint, at, data FROM mail_connection_events WHERE trace_id = ? AND event = 'virus_verdict'", [$message]);
        foreach ($tenants as $tenant) {
            $this->copy($tenant, [$message, $connection]);
            foreach ($scans as $scan) {
                if ($scan['tenant_hint'] === null || (int) $scan['tenant_hint'] === $tenant) {
                    $this->countScan($tenant, $message, $scan);
                }
            }
        }
        $this->db->execute('DELETE FROM mail_connection_events WHERE trace_id = ?', [$message]);
    }

    /**
     * The usage metrics of a virus scan (docs/VIRUS-SCANNING.md section 8, slice V5), counted for each tenant whose
     * trace gets the virus_verdict event, so a count is never higher than the trace says: virus_scanned for a message
     * the scanner answered for (clean or infected), virus_infected besides for one it found a virus in (received or
     * sent), virus_unscanned for one it could not answer for. Once per message (usage_subjects), on the scan's day.
     *
     * @param array<string, mixed> $scan the virus_verdict row
     */
    private function countScan(int $tenant, string $message, array $scan): void
    {
        $data = json_decode((string) $scan['data'], true, 8);
        $metrics = match (is_array($data) ? ($data['result'] ?? null) : null) {
            'clean' => [UsageRecorder::VIRUS_SCANNED],
            'infected' => [UsageRecorder::VIRUS_SCANNED, UsageRecorder::VIRUS_INFECTED],
            'unscanned' => [UsageRecorder::VIRUS_UNSCANNED],
            default => [],
        };
        foreach ($metrics as $metric) {
            $this->usage?->record($tenant, $metric, 1, 'mail_trace', $message, (string) $scan['at']);
        }
    }

    /** A connection's events go to every tenant that holds one of its messages, or that it names (a login). */
    private function attributeConnection(string $connection): void
    {
        $tenants = array_map('intval', $this->db->column(
            'SELECT DISTINCT tenant_id FROM mail_trace_events WHERE trace_id = ? OR trace_id LIKE ?'
            . ' UNION SELECT DISTINCT tenant_hint FROM mail_connection_events WHERE trace_id = ? AND tenant_hint IS NOT NULL',
            [$connection, str_replace('_', '\_', $connection) . '.%', $connection],
        ));
        foreach ($tenants as $tenant) {
            $this->copy($tenant, [$connection]);
        }
    }

    /** @return list<int> */
    private function tenantsOf(string $message): array
    {
        return array_map('intval', $this->db->column(
            'SELECT DISTINCT tenant_hint FROM mail_connection_events WHERE trace_id = ? AND tenant_hint IS NOT NULL'
            . ' UNION SELECT DISTINCT tenant_id FROM mail_trace_events WHERE trace_id = ?',
            [$message, $message],
        ));
    }

    /**
     * Copies the events of $traces that are the tenant's to see: those that name no tenant (the connection, the
     * sender, the checks, the verdict) and those that name this one. An event that names another tenant (its
     * mailbox as a recipient, its copy stored, its login) is never copied: a message to two tenants does not tell
     * either who else got it, as the envelope's recipients are not in the message either.
     *
     * @param list<string> $traces
     */
    private function copy(int $tenant, array $traces): void
    {
        $in = implode(', ', array_fill(0, count($traces), '?'));
        $this->db->execute(
            'INSERT IGNORE INTO mail_trace_events (tenant_id, trace_id, seq, at, event, address_hmac, address_enc, message_id, outcome, data)'
            . " SELECT ?, trace_id, seq, at, event, address_hmac, address_enc, message_id, outcome, data FROM mail_connection_events WHERE trace_id IN ($in)"
            . ' AND (tenant_hint IS NULL OR tenant_hint = ?)',
            [$tenant, ...$traces, $tenant],
        );
    }

    /**
     * The tenant's message traces, newest first, with the search's filters: an address it was sent to or from (by
     * its keyed hash, never a LIKE on clear text), a Message-ID, an outcome it had, and when its first event was.
     *
     * @param array{recipient?: ?string, sender?: ?string, message_id?: ?string, outcome?: ?string, since?: ?\DateTimeImmutable, until?: ?\DateTimeImmutable} $filters
     * @return Page<array{trace_id: string, first_at: string, last_at: string, events: int, outcome: ?string}>
     */
    public function search(int $tenantId, array $filters, int $limit, ?string $cursor): Page
    {
        $where = ['tenant_id = ?', "INSTR(trace_id, '.') > 0"];
        $params = [$tenantId];
        foreach (['recipient' => 'rcpt', 'sender' => 'mail_from'] as $key => $event) {
            if (($filters[$key] ?? null) !== null) {
                $where[] = 'trace_id IN (SELECT trace_id FROM mail_trace_events WHERE tenant_id = ? AND address_hmac = ? AND event = ?)';
                array_push($params, $tenantId, $this->hasher->email(strtolower((string) $filters[$key])), $event);
            }
        }
        if (($filters['message_id'] ?? null) !== null) {
            $where[] = 'trace_id IN (SELECT trace_id FROM mail_trace_events WHERE tenant_id = ? AND message_id = ?)';
            array_push($params, $tenantId, $filters['message_id']);
        }
        if (($filters['outcome'] ?? null) !== null) {
            $where[] = 'trace_id IN (SELECT trace_id FROM mail_trace_events WHERE tenant_id = ? AND outcome = ?)';
            array_push($params, $tenantId, $filters['outcome']);
        }
        $having = [];
        $hparams = [];
        if (($filters['since'] ?? null) !== null) {
            $having[] = 'first_at >= ?';
            $hparams[] = $filters['since']->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d H:i:s.u');
        }
        if (($filters['until'] ?? null) !== null) {
            $having[] = 'first_at < ?';
            $hparams[] = $filters['until']->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d H:i:s.u');
        }
        if ($cursor !== null) {
            [$cursorAt, $cursorTrace] = self::parseCursor($cursor);
            $having[] = '(first_at < ? OR (first_at = ? AND trace_id < ?))';
            array_push($hparams, $cursorAt, $cursorAt, $cursorTrace);
        }
        $rows = $this->db->rows(
            "SELECT trace_id, MIN(at) AS first_at, MAX(at) AS last_at, COUNT(*) AS events, GROUP_CONCAT(outcome ORDER BY seq DESC SEPARATOR ',') AS outcomes"
            . ' FROM mail_trace_events WHERE ' . implode(' AND ', $where) . ' GROUP BY trace_id'
            . ($having === [] ? '' : ' HAVING ' . implode(' AND ', $having))
            . ' ORDER BY first_at DESC, trace_id DESC LIMIT ' . ($limit + 1),
            [...$params, ...$hparams],
        );
        $next = null;
        if (count($rows) > $limit) {
            array_pop($rows);
            $last = $rows[count($rows) - 1];
            $next = self::cursor((string) $last['first_at'], (string) $last['trace_id']);
        }
        $traces = array_map(static fn (array $r): string => (string) $r['trace_id'], $rows);
        $more = $this->summaries($tenantId, $traces);
        $counts = $this->eventCounts($tenantId, $traces);
        return new Page(array_map(static fn (array $r): array => [
            'trace_id' => (string) $r['trace_id'],
            'first_at' => self::api((string) $r['first_at']),
            'last_at' => self::api((string) $r['last_at']),
            'events' => $counts[(string) $r['trace_id']] ?? (int) $r['events'],
            'outcome' => self::outcome($r['outcomes'] === null ? [] : explode(',', (string) $r['outcomes'])),
            'virus' => $r['outcomes'] !== null && in_array('virus', explode(',', (string) $r['outcomes']), true),
        ] + ($more[(string) $r['trace_id']] ?? self::EMPTY_SUMMARY), $rows), $next);
    }

    /**
     * How many events each message trace has as get() shows it (QA report 9): its own and its connection's, the
     * tenant's rows only, so a search row and the trace's page give the same number.
     *
     * @param list<string> $traces message trace ids
     * @return array<string, int>
     */
    private function eventCounts(int $tenantId, array $traces): array
    {
        if ($traces === []) {
            return [];
        }
        $all = array_values(array_unique([...$traces, ...array_map(self::connectionOf(...), $traces)]));
        $in = implode(', ', array_fill(0, count($all), '?'));
        $per = [];
        foreach ($this->db->rows("SELECT trace_id, COUNT(*) AS n FROM mail_trace_events WHERE tenant_id = ? AND trace_id IN ($in) GROUP BY trace_id", [$tenantId, ...$all]) as $row) {
            $per[(string) $row['trace_id']] = (int) $row['n'];
        }
        $out = [];
        foreach ($traces as $trace) {
            $out[$trace] = ($per[$trace] ?? 0) + ($per[self::connectionOf($trace)] ?? 0);
        }
        return $out;
    }

    /** At most this many recipients a search row names; recipient_count says how many there were. */
    public const int SUMMARY_RECIPIENTS = 10;
    private const array EMPTY_SUMMARY = ['sender' => null, 'recipients' => [], 'recipient_count' => 0, 'message_id' => null, 'score' => null];

    /**
     * Who and what each message of a search page was (M5.4), from the tenant's own rows only: the envelope sender
     * (null for the null sender), the recipients this tenant holds (a message to two tenants names only each one's
     * own), the Message-ID and the spam score. One query for the whole page; addresses decrypted as get() does.
     *
     * @param list<string> $traces
     * @return array<string, array{sender: ?string, recipients: list<string>, recipient_count: int, message_id: ?string, score: ?string}>
     */
    private function summaries(int $tenantId, array $traces): array
    {
        if ($traces === []) {
            return [];
        }
        $in = implode(', ', array_fill(0, count($traces), '?'));
        $rows = $this->db->rows(
            "SELECT trace_id, seq, event, address_enc, message_id, data FROM mail_trace_events WHERE tenant_id = ? AND trace_id IN ($in)"
            . " AND event IN ('mail_from', 'rcpt', 'spam_verdict') ORDER BY trace_id, seq",
            [$tenantId, ...$traces],
        );
        $out = [];
        foreach ($rows as $r) {
            $trace = (string) $r['trace_id'];
            $out[$trace] ??= self::EMPTY_SUMMARY;
            if ($r['event'] === 'mail_from') {
                $out[$trace]['sender'] = $this->address($r);
            } elseif ($r['event'] === 'rcpt') {
                $data = json_decode((string) $r['data'], true, 8);
                if (is_array($data) && ($data['code'] ?? null) !== 250) {
                    continue; // a recipient refused at RCPT was never this message's
                }
                $out[$trace]['recipient_count']++;
                $address = $this->address($r);
                if ($address !== null && count($out[$trace]['recipients']) < self::SUMMARY_RECIPIENTS) {
                    $out[$trace]['recipients'][] = $address;
                }
            } else {
                $out[$trace]['message_id'] = $r['message_id'] === null ? null : (string) $r['message_id'];
                $data = json_decode((string) $r['data'], true, 8);
                $out[$trace]['score'] = is_array($data) && is_string($data['score'] ?? null) && strlen($data['score']) <= 16 ? $data['score'] : null;
            }
        }
        return $out;
    }

    /**
     * The envelope sender, Message-ID and score of each of the tenant's message traces (the quarantine list, M1.11
     * part 3), from the tenant's own rows as a search row has them.
     *
     * @param list<string> $traces
     * @return array<string, array{sender: ?string, message_id: ?string, score: ?string}>
     */
    public function senders(int $tenantId, array $traces): array
    {
        return array_map(
            static fn (array $s): array => ['sender' => $s['sender'], 'message_id' => $s['message_id'], 'score' => $s['score']],
            $this->summaries($tenantId, array_values(array_unique($traces))),
        );
    }

    /**
     * What the scanner found in each held copy (V5): the names on its quarantined event, by "trace id seq", from the
     * tenant's own rows. A copy whose trace is gone, or that was not held for a virus, has none.
     *
     * @param list<array{0: string, 1: int}> $copies trace id and seq of each held copy
     * @return array<string, list<string>>
     */
    public function heldVirusNames(int $tenantId, array $copies): array
    {
        $traces = array_values(array_unique(array_map(static fn (array $c): string => $c[0], $copies)));
        if ($traces === []) {
            return [];
        }
        $in = implode(', ', array_fill(0, count($traces), '?'));
        $out = [];
        foreach ($this->db->rows("SELECT trace_id, seq, data FROM mail_trace_events WHERE tenant_id = ? AND event = 'quarantined' AND trace_id IN ($in)", [$tenantId, ...$traces]) as $r) {
            $data = json_decode((string) $r['data'], true, 8);
            if (is_array($data) && ($data['reason'] ?? null) === 'virus') {
                $out[$r['trace_id'] . ' ' . $r['seq']] = self::names($data['names'] ?? null);
            }
        }
        return $out;
    }

    /**
     * The connect-time checks' data (#1554), as mk-mail bounds it: rdns and dnsbl keep only their known fields, each
     * of its type, and a field they do not know is dropped; helo drops its check fields when they are not booleans.
     * A string that is too long is cut, not refused. An rdns event without a known result, or a dnsbl event whose
     * zones are not a list, is not valid (null).
     */
    private static function connectCheck(string $event, \stdClass $data): ?\stdClass
    {
        $cut = static fn (mixed $v, int $max): ?string => is_string($v) ? mb_strcut($v, 0, $max, 'UTF-8') : null;
        $count = static fn (mixed $v, int $max): int => is_int($v) && $v >= 0 ? min($v, $max) : 0;
        switch ($event) {
            case 'rdns':
                if (!in_array($data->result ?? null, self::RDNS_RESULTS, true)) {
                    return null;
                }
                return (object) [
                    'result' => $data->result, 'name' => $cut($data->name ?? null, 253) ?? '',
                    'names_checked' => $count($data->names_checked ?? null, 3), 'ms' => $count($data->ms ?? null, 600_000),
                ];
            case 'dnsbl':
                if (!is_array($data->zones ?? null)) {
                    return null;
                }
                $zones = [];
                foreach (array_slice($data->zones, 0, 8) as $z) {
                    if (!$z instanceof \stdClass || !is_string($z->zone ?? null)) {
                        continue;
                    }
                    $codes = array_values(array_filter(
                        is_array($z->codes ?? null) ? array_slice($z->codes, 0, 8) : [],
                        static fn (mixed $c): bool => is_string($c) && strlen($c) <= 45,
                    ));
                    $zones[] = (object) [
                        'zone' => $cut($z->zone, 253), 'listed' => ($z->listed ?? null) === true, 'codes' => $codes,
                        'ms' => $count($z->ms ?? null, 600_000), 'error' => $cut($z->error ?? null, 200),
                    ];
                }
                $action = in_array($data->action ?? null, self::DNSBL_ACTIONS, true) ? $data->action : 'none';
                return (object) ['zones' => $zones, 'action' => $action];
            default: // helo
                foreach (['is_ip_literal', 'fqdn', 'our_name', 'matches_rdns'] as $key) {
                    if (property_exists($data, $key) && !is_bool($data->$key) && !($key === 'matches_rdns' && $data->$key === null)) {
                        unset($data->$key);
                    }
                }
                return $data;
        }
    }

    /**
     * Virus names as mk-mail bounds them (at most 8, each at most 128 printable ASCII bytes); anything else is left out.
     *
     * @return list<string>
     */
    public static function names(mixed $names): array
    {
        return array_values(array_filter(
            is_array($names) ? array_slice($names, 0, 8) : [],
            static fn (mixed $n): bool => is_string($n) && $n !== '' && strlen($n) <= 128 && preg_match('/^[\x20-\x7e]+$/', $n) === 1,
        ));
    }

    /** How far back a mailbox's sent messages refused for a virus are counted, and how many of them are listed. */
    public const int VIRUS_OUTBOUND_DAYS = 30;
    public const int VIRUS_OUTBOUND_LISTED = 20;

    /**
     * The messages a mailbox sent that were refused for a virus in the last 30 days (docs/VIRUS-SCANNING.md, section
     * 2.2, slice V4): a sign that the mailbox or the computer behind it is compromised. mk-mail names the sending
     * mailbox in the virus_verdict event of a sent message, so they are found by its keyed hash in the tenant's own
     * rows, newest first, each with its trace id and what was found. Nothing pauses the mailbox (decision D19).
     *
     * @return array{days: int, count: int, messages: list<array{trace_id: string, at: string, names: list<string>}>}
     */
    public function virusOutbound(int $tenantId, string $address): array
    {
        $since = $this->clock->now()->setTimezone(new \DateTimeZone('UTC'))->modify('-' . self::VIRUS_OUTBOUND_DAYS . ' days')->format('Y-m-d H:i:s.u');
        $where = "tenant_id = ? AND address_hmac = ? AND event = 'virus_verdict' AND outcome = 'virus' AND at >= ?";
        $params = [$tenantId, $this->hasher->email(strtolower($address)), $since];
        $count = (int) $this->db->value("SELECT COUNT(*) FROM mail_trace_events WHERE $where", $params);
        $rows = $count === 0 ? [] : $this->db->rows("SELECT trace_id, at, data FROM mail_trace_events WHERE $where ORDER BY at DESC, trace_id DESC LIMIT " . self::VIRUS_OUTBOUND_LISTED, $params);
        return [
            'days' => self::VIRUS_OUTBOUND_DAYS,
            'count' => $count,
            'messages' => array_map(static function (array $r): array {
                $data = json_decode((string) $r['data'], true, 8);
                $names = is_array($data) && is_array($data['names'] ?? null) ? $data['names'] : [];
                return [
                    'trace_id' => (string) $r['trace_id'],
                    'at' => self::api((string) $r['at']),
                    'names' => array_values(array_filter(array_slice($names, 0, 8), static fn (mixed $n): bool => is_string($n) && $n !== '' && strlen($n) <= 128)),
                ];
            }, $rows),
        ];
    }

    /** Seq of a release: 2^21 plus the recipient's place, as the held copy's quarantined event has 2^20 plus it. */
    public const int RELEASE_SEQ = 1 << 21;
    private const int DELIVERY_SEQ = 1 << 20;

    /**
     * Records that a held copy was released into its mailbox (M1.11 part 3; section 3's `released`), in the tenant's
     * trace at once: who released it, through which call, and the folder and UID it has now. Once per copy.
     *
     * @param array{mailbox: string, folder: string, uid: int, by: string, via: string} $data
     */
    public function recordReleased(int $tenantId, string $traceId, int $heldSeq, array $data): void
    {
        $seq = self::RELEASE_SEQ + max(0, $heldSeq - self::DELIVERY_SEQ);
        $this->db->execute(
            'INSERT IGNORE INTO mail_trace_events (tenant_id, trace_id, seq, at, event, address_hmac, address_enc, message_id, outcome, data)'
            . " VALUES (?, ?, ?, ?, 'released', NULL, NULL, NULL, NULL, ?)",
            [$tenantId, $traceId, $seq, $this->clock->now()->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d H:i:s.u'), json_encode($data, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE)],
        );
    }

    /**
     * What happened to a message, in one word: rejected, else quarantine, else tag, else accepted (a quarantined or
     * tagged message was accepted too); null while it has none of them.
     *
     * @param list<string> $outcomes
     */
    private static function outcome(array $outcomes): ?string
    {
        foreach (['rejected', 'quarantine', 'tag', 'accepted'] as $o) {
            if (in_array($o, $outcomes, true)) {
                return $o;
            }
        }
        return null;
    }

    /**
     * Every event of one trace the tenant holds, in order: for a message, its connection's events too. Null when the
     * tenant holds none.
     *
     * @return array{trace_id: string, connection_trace_id: string, events: list<array<string, mixed>>}|null
     */
    public function get(int $tenantId, string $traceId): ?array
    {
        if (preg_match(self::TRACE_ID, $traceId) !== 1) {
            return null;
        }
        $connection = self::connectionOf($traceId);
        $own = (int) $this->db->value('SELECT COUNT(*) FROM mail_trace_events WHERE tenant_id = ? AND trace_id = ?', [$tenantId, $traceId]);
        if ($own === 0) {
            return null;
        }
        $rows = $this->db->rows(
            'SELECT trace_id, seq, at, event, address_enc, data FROM mail_trace_events WHERE tenant_id = ? AND trace_id IN (?, ?)'
            . ' ORDER BY at, trace_id, seq',
            [$tenantId, $traceId, $connection],
        );
        return [
            'trace_id' => $traceId,
            'connection_trace_id' => $connection,
            'events' => array_map(fn (array $r): array => [
                'trace_id' => (string) $r['trace_id'],
                'seq' => (int) $r['seq'],
                'at' => self::api((string) $r['at']),
                'event' => (string) $r['event'],
                'address' => $this->address($r),
                'data' => json_decode((string) $r['data'], false, 32, JSON_THROW_ON_ERROR),
            ], $rows),
        ];
    }

    /**
     * The platform's own trace, for operators (#1551; docs/MAILSERVER.md, section 3): what stays in
     * mail_connection_events, by connection, newest first by its first event. That is every connection's own events,
     * and the messages that reached no tenant (refused before any accepted recipient: an unknown recipient, a
     * scanner, a blocklist). Filters combine: an address one of its events is about (by its keyed hash), and when its
     * first event was. Read-only: nothing here changes a row.
     *
     * @param array{address?: ?string, since?: ?\DateTimeImmutable, until?: ?\DateTimeImmutable} $filters
     * @return Page<array{trace_id: string, first_at: string, last_at: string, events: int, messages: int, rejected: bool, remote_ip: ?string}>
     */
    public function platformSearch(array $filters, int $limit, ?string $cursor): Page
    {
        $where = [];
        $params = [];
        if (($filters['address'] ?? null) !== null) {
            $where[] = "SUBSTRING_INDEX(trace_id, '.', 1) IN (SELECT SUBSTRING_INDEX(trace_id, '.', 1) FROM mail_connection_events WHERE address_hmac = ?)";
            $params[] = $this->hasher->email(strtolower((string) $filters['address']));
        }
        $having = [];
        $hparams = [];
        foreach (['since' => 'first_at >= ?', 'until' => 'first_at < ?'] as $key => $sql) {
            if (($filters[$key] ?? null) !== null) {
                $having[] = $sql;
                $hparams[] = $filters[$key]->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d H:i:s.u');
            }
        }
        if ($cursor !== null) {
            if (preg_match(self::PLATFORM_CURSOR, $cursor, $m) !== 1) {
                throw Failure::field('/cursor', 'format', 'The cursor is not one this API returned.');
            }
            $having[] = '(first_at < ? OR (first_at = ? AND connection < ?))';
            array_push($hparams, "$m[1] $m[2]", "$m[1] $m[2]", $m[3]);
        }
        $rows = $this->db->rows(
            "SELECT SUBSTRING_INDEX(trace_id, '.', 1) AS connection, MIN(at) AS first_at, MAX(at) AS last_at, COUNT(*) AS events,"
            . " COUNT(DISTINCT CASE WHEN INSTR(trace_id, '.') > 0 THEN trace_id END) AS messages, SUM(event = 'rejected') AS rejected"
            . ' FROM mail_connection_events' . ($where === [] ? '' : ' WHERE ' . implode(' AND ', $where))
            . ' GROUP BY connection' . ($having === [] ? '' : ' HAVING ' . implode(' AND ', $having))
            . ' ORDER BY first_at DESC, connection DESC LIMIT ' . ($limit + 1),
            [...$params, ...$hparams],
        );
        $next = null;
        if (count($rows) > $limit) {
            array_pop($rows);
            $last = $rows[count($rows) - 1];
            $next = str_replace(' ', 'T', (string) $last['first_at']) . '_' . $last['connection'];
        }
        $remote = [];
        $connections = array_map(static fn (array $r): string => (string) $r['connection'], $rows);
        if ($connections !== []) {
            $in = implode(', ', array_fill(0, count($connections), '?'));
            foreach ($this->db->rows("SELECT trace_id, data FROM mail_connection_events WHERE event = 'connected' AND trace_id IN ($in)", $connections) as $c) {
                $data = json_decode((string) $c['data'], true, 8);
                $ip = is_array($data) && is_string($data['remote_ip'] ?? null) && strlen($data['remote_ip']) <= 64 ? $data['remote_ip'] : null;
                $remote[(string) $c['trace_id']] = $ip;
            }
        }
        return new Page(array_map(static fn (array $r): array => [
            'trace_id' => (string) $r['connection'],
            'first_at' => self::api((string) $r['first_at']),
            'last_at' => self::api((string) $r['last_at']),
            'events' => (int) $r['events'],
            'messages' => (int) $r['messages'],
            'rejected' => (int) $r['rejected'] > 0,
            'remote_ip' => $remote[(string) $r['connection']] ?? null,
        ], $rows), $next);
    }

    /**
     * Every event the platform's table holds for one connection, in order (#1551): its own and those of its messages
     * that are still there. A message's trace id finds its connection. Null when the table holds none of it: it was
     * never posted, or its 30 days have passed. The tenant an event named is never shown.
     *
     * @return array{trace_id: string, events: list<array<string, mixed>>}|null
     */
    public function platformGet(string $traceId): ?array
    {
        if (preg_match(self::TRACE_ID, $traceId) !== 1) {
            return null;
        }
        $connection = self::connectionOf($traceId);
        $rows = $this->db->rows(
            'SELECT trace_id, seq, at, event, address_enc, data FROM mail_connection_events WHERE trace_id = ? OR trace_id LIKE ?'
            . ' ORDER BY at, trace_id, seq',
            [$connection, str_replace('_', '\_', $connection) . '.%'],
        );
        if ($rows === []) {
            return null;
        }
        return [
            'trace_id' => $connection,
            'events' => array_map(fn (array $r): array => [
                'trace_id' => (string) $r['trace_id'],
                'seq' => (int) $r['seq'],
                'at' => self::api((string) $r['at']),
                'event' => (string) $r['event'],
                'address' => $this->address($r),
                'data' => json_decode((string) $r['data'], false, 32, JSON_THROW_ON_ERROR),
            ], $rows),
        ];
    }

    private const string PLATFORM_CURSOR = '/^(\d{4}-\d{2}-\d{2})T(\d{2}:\d{2}:\d{2}\.\d{6})_(tr_[A-Z2-7]{26})$/';

    /** Whether the cursor has the form platformSearch returns. */
    public static function validPlatformCursor(string $cursor): bool
    {
        return preg_match(self::PLATFORM_CURSOR, $cursor) === 1;
    }

    /** @param array<string, mixed> $r */
    private function address(array $r): ?string
    {
        if ($r['address_enc'] === null) {
            return null;
        }
        try {
            return $this->encryptor->decrypt((string) $r['address_enc'], self::context((string) $r['trace_id'], (int) $r['seq']));
        } catch (CryptoException) {
            return null; // a row that does not decrypt is shown without its address, never another one
        }
    }

    private static function context(string $trace, int $seq): string
    {
        return "mail_trace:$trace:$seq";
    }

    public static function connectionOf(string $trace): string
    {
        return explode('.', $trace, 2)[0];
    }

    /** RFC 3339 with up to nanoseconds and a zone, years 2000 to 9999; in UTC. */
    public static function time(string $value): ?\DateTimeImmutable
    {
        if (preg_match('/^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}:\d{2})$/', $value, $m) !== 1) {
            return null;
        }
        $fraction = substr(str_pad($m[2], 6, '0'), 0, 6);
        $t = \DateTimeImmutable::createFromFormat('Y-m-d\TH:i:s.uP', $m[1] . '.' . $fraction . ($m[3] === 'Z' ? '+00:00' : $m[3]));
        if ($t === false || \DateTimeImmutable::getLastErrors() !== false) {
            return null;
        }
        $t = $t->setTimezone(new \DateTimeZone('UTC'));
        $year = (int) $t->format('Y');
        return $year < 2000 || $year > 9999 ? null : $t;
    }

    private static function api(string $dbTime): string
    {
        return (new \DateTimeImmutable($dbTime, new \DateTimeZone('UTC')))->format('Y-m-d\TH:i:s.u\Z');
    }

    private static function cursor(string $firstAt, string $trace): string
    {
        return str_replace(' ', 'T', $firstAt) . '_' . $trace;
    }

    /** @return array{string, string} */
    private static function parseCursor(string $cursor): array
    {
        if (preg_match('/^(\d{4}-\d{2}-\d{2})T(\d{2}:\d{2}:\d{2}\.\d{6})_(tr_[A-Z2-7]{26}\.[1-9][0-9]{0,8})$/', $cursor, $m) !== 1) {
            throw Failure::field('/cursor', 'format', 'The cursor is not one this API returned.');
        }
        return [$m[1] . ' ' . $m[2], $m[3]];
    }

    /** Whether the cursor has the form this API returns. */
    public static function validCursor(string $cursor): bool
    {
        return preg_match('/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}_tr_[A-Z2-7]{26}\.[1-9][0-9]{0,8}$/', $cursor) === 1;
    }
}
