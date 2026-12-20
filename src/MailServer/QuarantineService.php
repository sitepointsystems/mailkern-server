<?php

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Db\Page;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Fields;
use Mailkern\Kernel\Ids;
use Mailkern\Kernel\Time;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * The tenant's quarantine (M1.11 part 3; docs/MAILSERVER.md section 4, "Spam folder and quarantine release"): the
 * messages mk-mail held outside their mailboxes, listed with quarantine:read, released into the Inbox with
 * quarantine:write (optionally allowing the sender for that mailbox from then on), deleted with quarantine:delete.
 *
 * A row is written when the trace's quarantined event arrives (MailTrace::ingest). The message stays in mk-mail's
 * store; a release or a removal asks mk-mail through its internal API (HeldMail), and only what mk-mail did is
 * written here. A release adds a `released` event to the message's trace.
 */
final class QuarantineService
{
    public const string PREFIX = 'hld';
    /** evicted (#1549): deleted because the tenant's quarantine was over its cap, oldest first. */
    public const array STATES = ['held', 'released', 'deleted', 'expired', 'evicted'];

    /**
     * Why a message is held (V5; docs/VIRUS-SCANNING.md section 8), kept in the row's verdict: quarantine for the spam
     * policy or a block rule (reason spam), virus for a virus the scanner found (reason virus).
     */
    public const string VERDICT_SPAM = 'quarantine';
    public const string VERDICT_VIRUS = 'virus';
    public const array REASONS = ['spam' => self::VERDICT_SPAM, 'virus' => self::VERDICT_VIRUS];

    /** The most held messages one retention run expires per tenant: each is a call to mk-mail. */
    public const int EXPIRE_BATCH = 200;

    /** Who expired a message, in decided_by. */
    public const string EXPIRED_BY = 'retention';

    /** Who evicted a message, in decided_by (#1549). */
    public const string EVICTED_BY = 'quarantine cap';

    /** The job that trims one tenant's quarantine after a trace batch brought it new held copies (#1549). */
    public const string TRIM_JOB = 'quarantine.trim';

    public function __construct(
        private readonly Connection $db,
        private readonly TenantRepository $tenants,
        private readonly MailTrace $trace,
        private readonly SenderRuleService $rules,
        private readonly AuditLog $audit,
        private readonly ?HeldMail $mail,
        // #1549: the platform's cap for a tenant without its own (MAILSERVER_QUARANTINE_CAP_BYTES)
        private readonly int $capDefault = Tenant::QUARANTINE_CAP_DEFAULT,
    ) {
    }

    /** The quarantine.trim job's tenant (#1549): trims it, if it still exists. */
    public function trimTenant(int $tenantId): int
    {
        $tenant = $this->tenants->byId($tenantId);
        return $tenant === null || $tenant->isInactive() ? 0 : $this->trim($tenant);
    }

    /**
     * The tenant's held messages, newest first: by default those still held; `state` all for every one.
     *
     * @return Page<array<string, mixed>>
     */
    public function list(Actor $actor, string $tenantPublicId, ?string $mailboxPublicId, string $state, int $limit, ?string $cursor, ?string $reason = null): Page
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::QUARANTINE_READ);
        $where = ['q.tenant_id = ?'];
        $params = [$tenant->id];
        if ($reason !== null) {
            $where[] = 'q.verdict = ?';
            $params[] = self::REASONS[$reason] ?? throw Failure::field('/reason', 'enum', 'One of: spam, virus.');
        }
        if ($mailboxPublicId !== null) {
            $where[] = 'm.public_id = ?';
            $params[] = $mailboxPublicId;
        }
        if ($state !== 'all') {
            $where[] = 'q.state = ?';
            $params[] = $state;
        }
        if ($cursor !== null) {
            $where[] = 'q.id < (SELECT c.id FROM mail_quarantine c WHERE c.tenant_id = ? AND c.public_id = ?)';
            array_push($params, $tenant->id, $cursor);
        }
        $rows = $this->db->rows(self::SELECT . ' WHERE ' . implode(' AND ', $where) . ' ORDER BY q.id DESC LIMIT ' . ($limit + 1), $params);
        $next = null;
        if (count($rows) > $limit) {
            array_pop($rows);
            $next = (string) $rows[count($rows) - 1]['public_id'];
        }
        return new Page($this->toApi($tenant, $rows), $next);
    }

    /** @return array<string, mixed> */
    public function get(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::QUARANTINE_READ);
        $row = $this->db->row(self::SELECT . ' WHERE q.tenant_id = ? AND q.public_id = ?', [$tenant->id, $publicId]) ?? throw Failure::notFound('held message');
        return $this->toApi($tenant, [$row])[0];
    }

    /**
     * Releases a held message into its mailbox's Inbox. With allow_sender the envelope sender is also allowed for that
     * mailbox (a block of it there becomes an allow), so its next message is not held. A message no longer held is a
     * conflict: already released or deleted (409 not_held), gone from the store (409 gone, and it is marked deleted),
     * or one the mailbox has no room for (409 over_quota, and it stays held).
     *
     * @return array<string, mixed>
     */
    public function release(Actor $actor, string $tenantPublicId, string $publicId, mixed $body): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::QUARANTINE_WRITE);
        $input = $body ?? [];
        if (!is_array($input)) {
            throw Failure::field('', 'type', 'The body is an object.');
        }
        $clean = (new Fields($input))->only(['allow_sender', 'confirm_virus'])->bool('allow_sender', 'allow_sender')->bool('confirm_virus', 'confirm_virus')->done();
        $allow = ($clean['allow_sender'] ?? false) === true;
        $confirmed = ($clean['confirm_virus'] ?? false) === true;
        if ($allow) {
            Access::requireScope($actor, Scope::SPAM_WRITE, $tenant->id);
        }
        $released = $this->db->transaction(function () use ($actor, $tenant, $publicId, $allow, $confirmed): ?array {
            $row = $this->lock($tenant, $publicId);
            // A virus hold (D25): released only after a second confirmation, never with an allow (the scan would
            // still hold the sender's next one), and audited with what was found.
            $virus = $row['verdict'] === self::VERDICT_VIRUS;
            $names = $virus ? ($this->trace->heldVirusNames($tenant->id, [[(string) $row['trace_id'], (int) $row['seq']]])[$row['trace_id'] . ' ' . $row['seq']] ?? []) : [];
            if ($virus && $allow) {
                throw Failure::conflict('virus_allow_sender', 'This message was held for a virus. Allowing its sender would not let the next one through, as an allowed sender is still scanned: release it without the allow.');
            }
            if ($virus && !$confirmed) {
                throw Failure::conflict('virus_confirmation_required', 'This message was held because it contains a virus' . ($names === [] ? '' : ' (' . implode(', ', $names) . ')') . '. Releasing it puts the virus into the mailbox: confirm with confirm_virus true.');
            }
            $answer = $this->ask('release', $row);
            if ($answer['status'] === 404) {
                $this->decide($row, 'deleted', 'mk-mail: no longer held');
                return null; // kept, then refused below
            }
            if ($answer['status'] === 409) {
                throw Failure::conflict('over_quota', 'The mailbox has no room for this message. Make room, or raise its quota, and release it again.');
            }
            $folder = $answer['body']['folder'] ?? null;
            $uid = $answer['body']['uid'] ?? null;
            if ($answer['status'] !== 200 || !is_string($folder) || !is_int($uid)) {
                throw Failure::unavailable('mail_server_error', 'The mail server could not release the message now. Try again later.');
            }
            $this->decide($row, 'released', $actor->labelIn($tenant->id));
            $this->trace->recordReleased($tenant->id, (string) $row['trace_id'], (int) $row['seq'], [
                'mailbox' => (string) $row['mailbox_public_id'], 'folder' => $folder, 'uid' => $uid,
                'by' => $actor->labelIn($tenant->id), 'via' => 'quarantine.release',
            ]);
            $rule = null;
            $sender = $allow ? ($this->trace->senders($tenant->id, [(string) $row['trace_id']])[(string) $row['trace_id']]['sender'] ?? null) : null;
            if ($allow && $sender !== null) {
                $rule = $this->rules->allowForMailbox($actor, $tenant->id, (int) $row['mailbox_id'], $sender);
            }
            $this->audit->record($actor, $tenant->id, 'quarantine.released', 'held_message', $publicId, [
                'mailbox' => (string) $row['mailbox_public_id'], 'trace_id' => (string) $row['trace_id'],
                'allow_sender' => $allow, 'sender_rule' => $rule,
            ] + ($virus ? ['reason' => 'virus', 'virus_names' => $names, 'confirmed' => true] : []));
            $item = $this->toApi($tenant, [$this->db->row(self::SELECT . ' WHERE q.id = ?', [(int) $row['id']]) ?? []])[0];
            return ['held_message' => $item, 'sender_rule_id' => $rule];
        });
        return $released ?? throw Failure::conflict('gone', 'The mail server no longer holds this message (its quarantine time passed, or it was removed).');
    }

    /**
     * What a held message's header says (M6.3), for the quarantine screen: the subject, the From, Reply-To, To and Cc
     * addresses, the Date and the Message-ID, as mk-mail read them from the held file (decoded and cut, never the
     * body). Only a message still held has one (409 not_held); one mk-mail no longer holds is marked deleted (409
     * gone). Nothing is written otherwise: reading the header is not a decision.
     *
     * @return array<string, mixed>
     */
    public function headers(Actor $actor, string $tenantPublicId, string $publicId): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::QUARANTINE_READ);
        $row = $this->db->row(self::SELECT . ' WHERE q.tenant_id = ? AND q.public_id = ?', [$tenant->id, $publicId]) ?? throw Failure::notFound('held message');
        if ($row['state'] !== 'held') {
            throw Failure::conflict('not_held', "This message is no longer held: it was {$row['state']}.");
        }
        $answer = $this->ask('headers', $row);
        if ($answer['status'] === 404) {
            $this->db->transaction(function () use ($row): void {
                $this->db->execute("UPDATE mail_quarantine SET state = 'deleted', decided_at = ?, decided_by_label = ? WHERE id = ? AND state = 'held'", [$this->db->now(), 'mk-mail: no longer held', (int) $row['id']]);
            });
            throw Failure::conflict('gone', 'The mail server no longer holds this message.');
        }
        if ($answer['status'] !== 200) {
            throw Failure::unavailable('mail_server_error', 'The mail server could not read the message now. Try again later.');
        }
        $b = $answer['body'];
        $text = static fn (mixed $v, int $max): ?string => is_string($v) ? mb_strcut($v, 0, $max, 'UTF-8') : null;
        $list = static function (mixed $v): array {
            $out = [];
            foreach (is_array($v) ? array_slice($v, 0, 10) : [] as $a) {
                if (is_array($a) && is_string($a['email'] ?? null)) {
                    $name = is_string($a['name'] ?? null) && $a['name'] !== '' ? mb_strcut($a['name'], 0, 200, 'UTF-8') : null;
                    $out[] = ['name' => $name, 'email' => mb_strcut($a['email'], 0, 254, 'UTF-8')];
                }
            }
            return $out;
        };
        $date = is_string($b['date'] ?? null) && preg_match('/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$/', $b['date']) === 1 ? $b['date'] : null;
        return [
            'object' => 'held_message_headers',
            'id' => (string) $row['public_id'],
            'subject' => $text($b['subject'] ?? null, 998),
            'from' => $list($b['from'] ?? null),
            'reply_to' => $list($b['reply_to'] ?? null),
            'to' => $list($b['to'] ?? null),
            'cc' => $list($b['cc'] ?? null),
            'more_recipients' => is_int($b['more_recipients'] ?? null) && $b['more_recipients'] > 0 ? $b['more_recipients'] : 0,
            'date' => $date,
            'message_id' => $text($b['message_id'] ?? null, 254),
            'cut' => ($b['cut'] ?? false) === true,
        ];
    }

    /** Deletes a held message for good: mk-mail removes the file, the row says deleted. Deleting it again is fine. */
    public function delete(Actor $actor, string $tenantPublicId, string $publicId): void
    {
        $tenant = $this->tenant($actor, $tenantPublicId, Scope::QUARANTINE_DELETE);
        $this->db->transaction(function () use ($actor, $tenant, $publicId): void {
            $row = $this->db->row(self::SELECT . ' WHERE q.tenant_id = ? AND q.public_id = ? FOR UPDATE', [$tenant->id, $publicId])
                ?? throw Failure::notFound('held message');
            if ($row['state'] === 'deleted' || $row['state'] === 'expired' || $row['state'] === 'evicted') {
                return;
            }
            if ($row['state'] === 'released') {
                throw Failure::conflict('released', 'This message was released into its mailbox; delete it there.');
            }
            $answer = $this->ask('delete', $row);
            if ($answer['status'] !== 200 || !is_bool($answer['body']['deleted'] ?? null)) {
                throw Failure::unavailable('mail_server_error', 'The mail server could not delete the message now. Try again later.');
            }
            $this->decide($row, 'deleted', $actor->labelIn($tenant->id));
            $this->audit->record($actor, $tenant->id, 'quarantine.deleted', 'held_message', $publicId, [
                'mailbox' => (string) $row['mailbox_public_id'], 'trace_id' => (string) $row['trace_id'],
            ]);
        });
    }

    /**
     * Expiry (M6.3; docs/MAILSERVER.md section 2, "Retention and erasure"): a message held longer than the tenant's
     * quarantine_days is removed by mk-mail and its row says expired, decided by retention. The retention run calls
     * this per tenant, at most EXPIRE_BATCH messages a run, oldest first; the next run goes on. Without the mail
     * server's address (MAILSERVER_URL) nothing expires: the files are mk-mail's, and a row is never marked for a
     * file that is still there. When mk-mail cannot be reached or refuses, the run stops and the rest stay held.
     *
     * @return int how many expired
     */
    public function expire(Tenant $tenant, int $days, \DateTimeImmutable $now): int
    {
        if ($this->mail === null || $days < 1) {
            return 0;
        }
        $cutoff = $now->modify("-$days days")->setTimezone(new \DateTimeZone('UTC'))->format('Y-m-d H:i:s.u');
        $ids = array_map('intval', $this->db->column("SELECT id FROM mail_quarantine WHERE tenant_id = ? AND state = 'held' AND held_at < ? ORDER BY held_at, id LIMIT " . self::EXPIRE_BATCH, [$tenant->id, $cutoff]));
        $expired = 0;
        $mail = $this->mail;
        foreach ($ids as $id) {
            // one message at a time, locked as a release locks it, so an owner's release and the expiry never cross
            /** @var ?bool $done */
            $done = $this->db->transaction(function () use ($id, $mail): ?bool {
                $row = $this->db->row(self::SELECT . " WHERE q.id = ? AND q.state = 'held' FOR UPDATE", [$id]);
                if ($row === null) {
                    return false; // decided meanwhile
                }
                try {
                    $answer = $mail->post('delete', ['tenant' => (string) $row['tenant_store_id'], 'mailbox' => (string) $row['mailbox_store_id'], 'blob' => (string) $row['blob_id']]);
                } catch (MailServerUnavailable) {
                    return null;
                }
                if ($answer['status'] !== 200 || !is_bool($answer['body']['deleted'] ?? null)) {
                    return null;
                }
                $this->decide($row, 'expired', self::EXPIRED_BY);
                return true;
            });
            if ($done === null) {
                break; // the mail server is away or refused: the rest wait for the next run
            }
            $expired += $done ? 1 : 0;
        }
        return $expired;
    }

    /**
     * The quarantine's cap per tenant (#1549; docs/MAILSERVER.md section 4): while the held copies' sizes add up to more
     * than the tenant's cap (its own quarantine_bytes, else the platform default), the oldest is deleted the way
     * expire() deletes one (mk-mail removes the file, locked as a release locks it) and its row says evicted, decided by
     * the quarantine cap. At most EXPIRE_BATCH a run, so a large excess goes down over several runs; mk-mail away or
     * refusing stops the run and nothing is marked. Called after a trace batch brought the tenant new held copies (the
     * quarantine.trim job) and in the hourly retention run.
     *
     * @return int how many were evicted
     */
    public function trim(Tenant $tenant): int
    {
        if ($this->mail === null) {
            return 0;
        }
        $cap = $tenant->quarantineCapBytes() ?? $this->capDefault;
        $over = (int) $this->db->value("SELECT COALESCE(SUM(size), 0) FROM mail_quarantine WHERE tenant_id = ? AND state = 'held'", [$tenant->id]) - $cap;
        if ($over <= 0) {
            return 0;
        }
        $evicted = 0;
        $mail = $this->mail;
        $rows = $this->db->rows("SELECT id, size FROM mail_quarantine WHERE tenant_id = ? AND state = 'held' ORDER BY held_at, id LIMIT " . self::EXPIRE_BATCH, [$tenant->id]);
        foreach ($rows as $candidate) {
            if ($over <= 0) {
                break;
            }
            /** @var ?bool $done */
            $done = $this->db->transaction(function () use ($candidate, $mail): ?bool {
                // a row a release holds is waited for, then skipped as no longer held: a release is never evicted
                $row = $this->db->row(self::SELECT . " WHERE q.id = ? AND q.state = 'held' FOR UPDATE", [(int) $candidate['id']]);
                if ($row === null) {
                    return false; // released, deleted or expired meanwhile
                }
                try {
                    $answer = $mail->post('delete', ['tenant' => (string) $row['tenant_store_id'], 'mailbox' => (string) $row['mailbox_store_id'], 'blob' => (string) $row['blob_id']]);
                } catch (MailServerUnavailable) {
                    return null;
                }
                if ($answer['status'] !== 200 || !is_bool($answer['body']['deleted'] ?? null)) {
                    return null;
                }
                $this->decide($row, 'evicted', self::EVICTED_BY);
                return true;
            });
            if ($done === null) {
                break; // the mail server is away or refused: the next run goes on
            }
            $over -= (int) $candidate['size']; // gone either way: evicted now, or decided by someone else meanwhile
            $evicted += $done ? 1 : 0;
        }
        return $evicted;
    }

    /**
     * What the tenant's quarantine holds now against its cap (#1549, K6): the held copies' bytes and count, and the
     * cap in bytes. Only held rows count.
     *
     * @return array{bytes: int, messages: int, cap_bytes: int}
     */
    public function usage(Tenant $tenant): array
    {
        $row = $this->db->row("SELECT COALESCE(SUM(size), 0) AS bytes, COUNT(*) AS messages FROM mail_quarantine WHERE tenant_id = ? AND state = 'held'", [$tenant->id]) ?? [];
        return ['bytes' => (int) ($row['bytes'] ?? 0), 'messages' => (int) ($row['messages'] ?? 0), 'cap_bytes' => $tenant->quarantineCapBytes() ?? $this->capDefault];
    }

    /**
     * The read-only count before the cap's deploy (#1549, K5; bin/mailkern mail:quarantine-usage): every tenant that
     * holds anything, how much against its cap, and the tenants over it, biggest excess first. Tenant public ids and
     * numbers only, never an address or a name. Nothing is changed.
     *
     * @return array{tenants: int, over: int, over_bytes: int, rows: list<array{tenant: string, bytes: int, messages: int, cap_bytes: int, over_bytes: int}>}
     */
    public function usageReport(): array
    {
        $held = $this->db->rows("SELECT tenant_id, COALESCE(SUM(size), 0) AS bytes, COUNT(*) AS messages FROM mail_quarantine WHERE state = 'held' GROUP BY tenant_id ORDER BY tenant_id");
        $rows = [];
        $overBytes = 0;
        foreach ($held as $h) {
            $tenant = $this->tenants->byId((int) $h['tenant_id']);
            if ($tenant === null) {
                continue;
            }
            $cap = $tenant->quarantineCapBytes() ?? $this->capDefault;
            $over = max(0, (int) $h['bytes'] - $cap);
            $overBytes += $over;
            $rows[] = ['tenant' => $tenant->publicId, 'bytes' => (int) $h['bytes'], 'messages' => (int) $h['messages'], 'cap_bytes' => $cap, 'over_bytes' => $over];
        }
        $overRows = array_values(array_filter($rows, static fn (array $r): bool => $r['over_bytes'] > 0));
        usort($overRows, static fn (array $a, array $b): int => [$b['over_bytes'], $a['tenant']] <=> [$a['over_bytes'], $b['tenant']]);
        return ['tenants' => count($rows), 'over' => count($overRows), 'over_bytes' => $overBytes, 'rows' => $overRows];
    }

    /**
     * usageReport() as the lines bin/mailkern mail:quarantine-usage prints.
     *
     * @param array{tenants: int, over: int, over_bytes: int, rows: list<array{tenant: string, bytes: int, messages: int, cap_bytes: int, over_bytes: int}>} $report
     * @return list<string>
     */
    public static function usageReportLines(array $report): array
    {
        $lines = ["Tenants holding quarantined mail: {$report['tenants']}.\n",
            "Over their quarantine cap: {$report['over']}, together {$report['over_bytes']} bytes over.\n"];
        foreach ($report['rows'] as $r) {
            $lines[] = "  {$r['tenant']}: {$r['bytes']} bytes in {$r['messages']} messages, cap {$r['cap_bytes']}, over by {$r['over_bytes']}.\n";
        }
        return $lines;
    }

    /**
     * The tenant's usage as the API answers it (#1549): for quarantine.list's `usage`.
     *
     * @return array{bytes: int, messages: int, cap_bytes: int}
     */
    public function usageFor(Actor $actor, string $tenantPublicId): array
    {
        return $this->usage($this->tenant($actor, $tenantPublicId, Scope::QUARANTINE_READ));
    }

    private const string SELECT ='SELECT q.*, m.public_id AS mailbox_public_id, m.address AS mailbox_address, m.store_id AS mailbox_store_id,'
        . ' m.deleted_at AS mailbox_deleted_at, t.mail_store_id AS tenant_store_id'
        . ' FROM mail_quarantine q JOIN mailboxes m ON m.id = q.mailbox_id JOIN tenants t ON t.id = q.tenant_id';

    /** @return array<string, mixed> the held row, locked */
    private function lock(Tenant $tenant, string $publicId): array
    {
        $row = $this->db->row(self::SELECT . ' WHERE q.tenant_id = ? AND q.public_id = ? FOR UPDATE', [$tenant->id, $publicId])
            ?? throw Failure::notFound('held message');
        if ($row['state'] !== 'held') {
            throw Failure::conflict('not_held', "This message is no longer held: it was {$row['state']}.");
        }
        if ($row['mailbox_deleted_at'] !== null) {
            throw Failure::conflict('mailbox_deleted', 'The mailbox of this message is deleted. Restore it before releasing the message.');
        }
        return $row;
    }

    /**
     * @param array<string, mixed> $row
     * @return array{status: int, body: array<string, mixed>}
     */
    private function ask(string $action, array $row): array
    {
        if ($this->mail === null) {
            throw Failure::unavailable('mail_server_unavailable', 'The mail server\'s internal API is not configured here (MAILSERVER_URL).');
        }
        try {
            return $this->mail->post($action, ['tenant' => (string) $row['tenant_store_id'], 'mailbox' => (string) $row['mailbox_store_id'], 'blob' => (string) $row['blob_id']]);
        } catch (MailServerUnavailable) {
            throw Failure::unavailable('mail_server_unavailable', 'The mail server cannot be reached now. Try again later.');
        }
    }

    /** @param array<string, mixed> $row */
    private function decide(array $row, string $state, string $by): void
    {
        $this->db->execute('UPDATE mail_quarantine SET state = ?, decided_at = ?, decided_by_label = ? WHERE id = ?', [$state, $this->db->now(), $by, (int) $row['id']]);
    }

    /**
     * @param list<array<string, mixed>> $rows
     * @return list<array<string, mixed>>
     */
    private function toApi(Tenant $tenant, array $rows): array
    {
        $who = $this->trace->senders($tenant->id, array_map(static fn (array $r): string => (string) $r['trace_id'], $rows));
        $virus = array_values(array_filter($rows, static fn (array $r): bool => $r['verdict'] === self::VERDICT_VIRUS));
        $names = $virus === [] ? [] : $this->trace->heldVirusNames($tenant->id, array_map(static fn (array $r): array => [(string) $r['trace_id'], (int) $r['seq']], $virus));
        $days = $tenant->effectiveRetention()['quarantine_days'];
        $expires = static fn (array $r): ?string => $r['state'] === 'held'
            ? Time::api((new \DateTimeImmutable(substr((string) $r['held_at'], 0, 23), new \DateTimeZone('UTC')))->modify("+$days days")->format('Y-m-d H:i:s.v'))
            : null;
        return array_map(static fn (array $r): array => [
            'id' => (string) $r['public_id'],
            'object' => 'held_message',
            'tenant_id' => $tenant->publicId,
            'mailbox_id' => (string) $r['mailbox_public_id'],
            'mailbox_address' => (string) $r['mailbox_address'],
            'trace_id' => (string) $r['trace_id'],
            'reason' => $r['verdict'] === self::VERDICT_VIRUS ? 'virus' : 'spam',
            'virus_names' => $names[$r['trace_id'] . ' ' . $r['seq']] ?? [],
            'sender' => $who[(string) $r['trace_id']]['sender'] ?? null,
            'message_id' => $who[(string) $r['trace_id']]['message_id'] ?? null,
            'score' => $who[(string) $r['trace_id']]['score'] ?? null,
            'size' => (int) $r['size'],
            'held_at' => (string) Time::api(substr((string) $r['held_at'], 0, 23)),
            'expires_at' => $expires($r),
            'state' => (string) $r['state'],
            'decided_at' => Time::api($r['decided_at'] === null ? null : (string) $r['decided_at']),
            'decided_by' => $r['decided_by_label'] === null ? null : (string) $r['decided_by_label'],
        ], $rows);
    }

    /** Whether a cursor is one list() returned: a held message's id. */
    public static function validCursor(string $cursor): bool
    {
        return Ids::valid($cursor, self::PREFIX);
    }

    /** The tenant in the path, if the actor reaches it (404 otherwise), and the scope there (403). */
    private function tenant(Actor $actor, string $tenantPublicId, string $scope): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, $scope, $tenant->id);
        return $tenant;
    }
}
