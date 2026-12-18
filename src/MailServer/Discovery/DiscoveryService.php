<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Discovery;

use Mailkern\Api\ApiResult;
use Mailkern\Audit\AuditLog;
use Mailkern\Db\Connection;
use Mailkern\Http\StreamSink;
use Mailkern\Kernel\Failure;
use Mailkern\Kernel\Ids;
use Mailkern\Kernel\Json;
use Mailkern\MailServer\MailboxDataAccess;
use Mailkern\MailServer\MailDirectory;
use Mailkern\MailServer\MailServerUnavailable;
use Mailkern\Tenancy\Access;
use Mailkern\Tenancy\Actor;
use Mailkern\Tenancy\Scope;
use Mailkern\Tenants\Tenant;
use Mailkern\Tenants\TenantRepository;

/**
 * eDiscovery across a tenant (M8.4, work item #469; docs/MAILSERVER.md, section 7): search the mail of all the
 * tenant's mailboxes and shared mailboxes at once, or of a list of them, their folders and what litigation holds kept
 * of them, and export what was found as a ZIP of the messages byte for byte with a manifest (mk-mail's
 * internal/discovery does the reading; PHP never reads the mail store).
 *
 * The owner's yes of 2026-12-15: the scope discovery:read, the tenant's owners only and an API key only when it names
 * it; every search and export names its case (a case or matter reference of 1 to 255 characters) and is audited as
 * discovery.searched or discovery.exported, with the case, the query, how many mailboxes and what came of it, never a
 * message's content. A deleted mailbox is searched too while its mail is kept (until it is erased).
 *
 * The input, for both: case (required), mailboxes (mailbox or shared mailbox ids; all the tenant's when left out),
 * text, from, to, subject (each at most 1,000 characters), after and before (a date or a date and time, after
 * inclusive), held (include, only, exclude), cursor (next_cursor of the call before), limit.
 */
final class DiscoveryService
{
    public const int MAX_CASE = 255;
    public const int MAX_TEXT = 1000;
    public const int MAX_MAILBOXES = 10_000;
    public const int MAX_PAGE = 500;
    public const int DEFAULT_PAGE = 100;
    public const int MAX_EXPORT = 1000;
    public const int DEFAULT_EXPORT = 200;
    public const int MAX_CURSOR = 200;
    public const array HELD = ['include', 'only', 'exclude'];

    private const string DATE = '/^\d{4}-\d{2}-\d{2}(?:T\d{2}:\d{2}(?::\d{2}(?:\.\d{1,6})?)?(?:Z|[+-]\d{2}:\d{2}))?$/';

    public function __construct(
        private readonly Connection $db,
        private readonly TenantRepository $tenants,
        private readonly AuditLog $audit,
        private readonly ?MailDiscovery $mail,
    ) {
    }

    /**
     * One page of the messages that meet the query, in a fixed order (the mailboxes, their folders, then what holds
     * kept). next_cursor goes on where this page stopped; mk-mail stops a call at its bounds of work too, so a page
     * may have fewer hits than limit and still a next_cursor.
     *
     * @param array<string, mixed> $input
     * @return array<string, mixed>
     */
    public function search(Actor $actor, string $tenantPublicId, array $input): array
    {
        $tenant = $this->tenant($actor, $tenantPublicId);
        [$q, $mailboxes, $listed] = $this->query($tenant, $input, self::MAX_PAGE, self::DEFAULT_PAGE);
        $byStore = array_column($mailboxes, null, 'store_id');
        $answer = ['hits' => [], 'next' => '', 'examined' => 0, 'unreadable' => 0];
        if ($q['body'] !== null) {
            if ($this->mail === null) {
                throw Failure::unavailable('mail_server_unavailable', 'The mail server\'s internal API is not configured here (MAILSERVER_URL).');
            }
            try {
                $got = $this->mail->search($q['body']);
            } catch (MailServerUnavailable) {
                throw Failure::unavailable('mail_server_unavailable', 'The mail server cannot be reached now. Try again later.');
            }
            self::refusal($got);
            $answer = $got['body'];
        }
        $data = [];
        foreach (is_array($answer['hits'] ?? null) ? $answer['hits'] : [] as $h) {
            $mb = is_array($h) && is_string($h['mailbox'] ?? null) ? ($byStore[$h['mailbox']] ?? null) : null;
            if ($mb === null || !in_array($h['area'] ?? null, ['folder', 'held'], true) || !is_string($h['blob'] ?? null) || preg_match('/^[0-9a-f]{32}$/', $h['blob']) !== 1) {
                continue; // never a mailbox that was not asked for, nor anything not in the answer's form
            }
            $data[] = [
                'object' => 'discovery_hit',
                'mailbox_id' => $mb['public_id'],
                'mailbox_address' => $mb['address'],
                'mailbox_kind' => $mb['kind'],
                'area' => $h['area'],
                'folder' => MailboxDataAccess::text($h['folder'] ?? null, 1024),
                'uid' => is_int($h['uid'] ?? null) && $h['area'] === 'folder' ? $h['uid'] : null,
                'ref' => $h['blob'],
                'received_at' => MailboxDataAccess::stamp($h['internal_date'] ?? null),
                'removed_at' => $h['area'] === 'held' ? MailboxDataAccess::stamp($h['removed'] ?? null) : null,
                'sent_at' => MailboxDataAccess::stamp($h['sent'] ?? null),
                'size' => is_int($h['size'] ?? null) && $h['size'] >= 0 ? $h['size'] : 0,
                'from' => MailboxDataAccess::text($h['from'] ?? null, 1000),
                'to' => MailboxDataAccess::text($h['to'] ?? null, 1000),
                'subject' => MailboxDataAccess::text($h['subject'] ?? null, 1000),
                'has_attachment' => ($h['has_attachment'] ?? false) === true,
            ];
        }
        $next = is_string($answer['next'] ?? null) && $answer['next'] !== '' ? self::encodeCursor($answer['next']) : null;
        $examined = is_int($answer['examined'] ?? null) ? $answer['examined'] : 0;
        $unreadable = is_int($answer['unreadable'] ?? null) ? $answer['unreadable'] : 0;
        $this->audit->record($actor, $tenant->id, 'discovery.searched', 'tenant', $tenant->publicId, $q['audit'] + [
            'mailboxes' => count($mailboxes), 'scope' => $listed ? 'listed' : 'all',
            'hits' => count($data), 'examined' => $examined, 'unreadable' => $unreadable, 'more' => $next !== null,
        ]);
        return [
            'object' => 'discovery_search',
            'case' => $q['audit']['case'],
            'mailboxes' => count($mailboxes),
            'data' => $data,
            'examined' => $examined,
            'unreadable' => $unreadable,
            'next_cursor' => $next,
        ];
    }

    /**
     * The messages that meet the query as a ZIP, streamed from mk-mail: messages/<mailbox>/<folder or held>/… .eml
     * and manifest.json last, with every message's SHA-256, the mailboxes' ids and addresses, and next (the cursor
     * for the next part; complete true when there is none). The export is audited before its first byte, so none
     * goes unrecorded; what it held is in its manifest. A ZIP without manifest.json was cut short.
     *
     * @param array<string, mixed> $input
     */
    public function export(Actor $actor, string $tenantPublicId, array $input): ApiResult
    {
        $tenant = $this->tenant($actor, $tenantPublicId);
        [$q, $mailboxes, $listed] = $this->query($tenant, $input, self::MAX_EXPORT, self::DEFAULT_EXPORT);
        if ($q['body'] === null) {
            throw Failure::conflict('no_mail_store', 'The tenant has no mail domain yet, so there is no mail to export.');
        }
        if ($this->mail === null) {
            throw Failure::unavailable('mail_server_unavailable', 'The mail server\'s internal API is not configured here (MAILSERVER_URL).');
        }
        $body = $q['body'];
        $body['labels'] = (object) array_map(static fn (array $m): array => ['id' => $m['public_id'], 'address' => $m['address']], array_column($mailboxes, null, 'store_id'));
        $this->audit->record($actor, $tenant->id, 'discovery.exported', 'tenant', $tenant->publicId, $q['audit'] + [
            'mailboxes' => count($mailboxes), 'scope' => $listed ? 'listed' : 'all',
        ]);
        $filename = 'ediscovery-' . $tenant->publicId . '-' . gmdate('Ymd\THis\Z') . '.zip';
        $mail = $this->mail;
        return new ApiResult(200, null, [
            'Content-Type' => 'application/zip',
            'Content-Disposition' => 'attachment; filename="' . $filename . '"',
            'X-Content-Type-Options' => 'nosniff',
        ], static function (StreamSink $out) use ($mail, $body): void {
            ignore_user_abort(true); // a client that leaves stops the transfer through write(), not mid-chunk
            try {
                $got = $mail->export($body, static function (): void {
                }, static fn (string $bytes): bool => $out->write($bytes));
            } catch (MailServerUnavailable) {
                self::problem($out, 503, 'mail_server_unavailable', 'The mail server cannot be reached now. Try again later.');
                return;
            }
            if ($got['status'] !== 200) {
                [$status, $code, $detail] = self::refusalOf($got['status'], is_string($got['body']['error'] ?? null) ? $got['body']['error'] : '');
                $status === 422
                    ? self::write($out, Failure::field($code === 'invalid_cursor' ? '/cursor' : '/text', $code, $detail))
                    : self::problem($out, $status, $code, $detail);
            }
        });
    }

    /**
     * The tenant, the parsed query with mk-mail's request body (null when the tenant has no mail store: nothing to
     * search), the mailboxes searched, and whether they were listed.
     *
     * @param array<string, mixed> $input
     * @return array{0: array{body: ?array<string, mixed>, audit: array<string, mixed>}, 1: list<array{public_id: string, address: string, kind: string, store_id: string}>, 2: bool}
     */
    private function query(Tenant $tenant, array $input, int $maxLimit, int $defaultLimit): array
    {
        $errors = [];
        $case = is_string($input['case'] ?? null) ? trim($input['case']) : null;
        if ($case === null || $case === '' || mb_strlen($case) > self::MAX_CASE || preg_match('/[\x00-\x1f\x7f]/u', $case) === 1) {
            $errors[] = ['pointer' => '/case', 'code' => 'required', 'message' => 'Name the case: a case or matter reference of 1 to ' . self::MAX_CASE . ' characters on one line.'];
        }
        $texts = [];
        foreach (['text', 'from', 'to', 'subject'] as $field) {
            $v = $input[$field] ?? '';
            if (!is_string($v) || !mb_check_encoding($v, 'UTF-8') || mb_strlen($v) > self::MAX_TEXT || preg_match('/[\x00-\x08\x0a-\x1f\x7f]/', $v) === 1) {
                $errors[] = ['pointer' => "/$field", 'code' => 'format', 'message' => "$field is a text of at most " . self::MAX_TEXT . ' characters on one line.'];
                continue;
            }
            if (trim($v) !== '') {
                // mk-mail counts bytes: a long text in a wide script is cut at a character, not refused
                $texts[$field] = mb_strcut(trim($v), 0, self::MAX_TEXT, 'UTF-8');
            }
        }
        $dates = [];
        foreach (['after', 'before'] as $field) {
            $v = $input[$field] ?? null;
            if ($v === null) {
                continue;
            }
            $at = is_string($v) && preg_match(self::DATE, $v) === 1 ? self::parseDate($v) : null;
            if ($at === null) {
                $errors[] = ['pointer' => "/$field", 'code' => 'format', 'message' => "$field is a date (2026-03-01) or a date and time with its zone (2026-03-01T08:00:00Z), from 1970 to 9999."];
                continue;
            }
            $dates[$field] = $at;
        }
        if (isset($dates['after'], $dates['before']) && $dates['after'] >= $dates['before']) {
            $errors[] = ['pointer' => '/before', 'code' => 'range', 'message' => 'before must be later than after.'];
        }
        $held = $input['held'] ?? 'include';
        if (!in_array($held, self::HELD, true)) {
            $errors[] = ['pointer' => '/held', 'code' => 'enum', 'message' => 'held is include (the folders and what litigation holds kept), only (only what holds kept) or exclude (only the folders).'];
            $held = 'include';
        }
        $limit = $input['limit'] ?? $defaultLimit;
        if (!is_int($limit) || $limit < 1 || $limit > $maxLimit) {
            $errors[] = ['pointer' => '/limit', 'code' => 'range', 'message' => "limit is a whole number from 1 to $maxLimit."];
            $limit = $defaultLimit;
        }
        $cursor = null;
        if (($input['cursor'] ?? null) !== null) {
            $cursor = is_string($input['cursor']) ? self::decodeCursor($input['cursor']) : null;
            if ($cursor === null) {
                $errors[] = ['pointer' => '/cursor', 'code' => 'format', 'message' => 'The cursor is not one this API returned.'];
            }
        }
        $listed = array_key_exists('mailboxes', $input) && $input['mailboxes'] !== null;
        if ($listed && (!is_array($input['mailboxes']) || !array_is_list($input['mailboxes']) || $input['mailboxes'] === [] || count($input['mailboxes']) > self::MAX_MAILBOXES)) {
            $errors[] = ['pointer' => '/mailboxes', 'code' => 'format', 'message' => 'mailboxes is a list of 1 to ' . self::MAX_MAILBOXES . ' mailbox or shared mailbox ids, or left out for all of them.'];
        }
        if ($errors !== []) {
            throw Failure::validation($errors);
        }
        $mailboxes = $listed ? $this->listed($tenant, $input['mailboxes']) : $this->all($tenant);
        $store = $this->db->value('SELECT mail_store_id FROM tenants WHERE id = ?', [$tenant->id]);
        $audit = ['case' => $case] + $texts + array_map(static fn (int $t): string => gmdate('Y-m-d\TH:i:s\Z', $t), $dates) + ['held' => $held] + ($cursor === null ? [] : ['continued' => true]);
        if (!is_string($store) || $mailboxes === []) {
            return [['body' => null, 'audit' => $audit], $mailboxes, $listed];
        }
        $body = ['tenant' => $store, 'mailboxes' => array_column($mailboxes, 'store_id'), 'held' => $held, 'limit' => $limit] + $texts + $dates;
        if ($cursor !== null) {
            $body['cursor'] = $cursor;
        }
        return [['body' => $body, 'audit' => $audit], $mailboxes, $listed];
    }

    /** @return list<array{public_id: string, address: string, kind: string, store_id: string}> */
    private function all(Tenant $tenant): array
    {
        $rows = $this->db->rows(
            'SELECT public_id, address, kind, store_id FROM mailboxes WHERE tenant_id = ? ORDER BY id LIMIT ' . (self::MAX_MAILBOXES + 1),
            [$tenant->id],
        );
        if (count($rows) > self::MAX_MAILBOXES) {
            throw Failure::conflict('too_many_mailboxes', 'The tenant has more than ' . self::MAX_MAILBOXES . ' mailboxes: name the ones to search in mailboxes.');
        }
        return array_map(self::row(...), $rows);
    }

    /**
     * The listed mailboxes, each one of the tenant's: an id that is not, or not an id, is 404 mailbox, as one that
     * does not exist.
     *
     * @param list<mixed> $ids
     * @return list<array{public_id: string, address: string, kind: string, store_id: string}>
     */
    private function listed(Tenant $tenant, array $ids): array
    {
        $wanted = [];
        foreach ($ids as $id) {
            if (!is_string($id) || !Ids::valid($id, MailDirectory::MAILBOX_PREFIX)) {
                throw Failure::notFound('mailbox');
            }
            $wanted[$id] = true;
        }
        $found = [];
        foreach (array_chunk(array_keys($wanted), 1000) as $chunk) {
            $rows = $this->db->rows(
                'SELECT public_id, address, kind, store_id FROM mailboxes WHERE tenant_id = ? AND public_id IN (' . implode(',', array_fill(0, count($chunk), '?')) . ')',
                [$tenant->id, ...$chunk],
            );
            foreach ($rows as $row) {
                $found[] = self::row($row);
            }
        }
        if (count($found) !== count($wanted)) {
            throw Failure::notFound('mailbox');
        }
        return $found;
    }

    /**
     * @param array<string, mixed> $row
     * @return array{public_id: string, address: string, kind: string, store_id: string}
     */
    private static function row(array $row): array
    {
        return ['public_id' => (string) $row['public_id'], 'address' => strtolower((string) $row['address']), 'kind' => (string) $row['kind'], 'store_id' => (string) $row['store_id']];
    }

    private function tenant(Actor $actor, string $tenantPublicId): Tenant
    {
        $tenant = $this->tenants->find($tenantPublicId) ?? throw Failure::notFound('tenant');
        Access::requireTenant($actor, $tenant->id, 'tenant');
        Access::requireScope($actor, Scope::DISCOVERY_READ, $tenant->id);
        return $tenant;
    }

    private static function parseDate(string $v): ?int
    {
        $at = strlen($v) === 10
            ? \DateTimeImmutable::createFromFormat('!Y-m-d', $v, new \DateTimeZone('UTC'))
            : date_create_immutable($v);
        if ($at === false || (strlen($v) === 10 && $at->format('Y-m-d') !== $v)) {
            return null;
        }
        $t = $at->getTimestamp();
        return $t >= 0 && $t <= 253402300799 ? $t : null;
    }

    /** mk-mail's cursor as the API gives it: opaque, so no one builds one. */
    private static function encodeCursor(string $cursor): ?string
    {
        return strlen($cursor) > 150 ? null : 'd' . rtrim(strtr(base64_encode($cursor), '+/', '-_'), '=');
    }

    private static function decodeCursor(string $cursor): ?string
    {
        if (strlen($cursor) > self::MAX_CURSOR || preg_match('/^d([A-Za-z0-9_-]+)$/', $cursor, $m) !== 1) {
            return null;
        }
        $raw = base64_decode(strtr($m[1], '-_', '+/'), true);
        // mk-mail's form: a mailbox id, a folder id or "held", and a UID or blob id (it checks them again)
        return is_string($raw) && preg_match('/^[0-9a-f-]{36}\.(?:[0-9a-f-]{36}|held)\.[0-9a-f]{1,32}$/', $raw) === 1 ? $raw : null;
    }

    /** @param array{status: int, body: array<string, mixed>} $got */
    private static function refusal(array $got): void
    {
        if ($got['status'] === 200) {
            return;
        }
        [$status, $code, $detail] = self::refusalOf($got['status'], is_string($got['body']['error'] ?? null) ? $got['body']['error'] : '');
        if ($status === 422) {
            throw Failure::field($code === 'invalid_cursor' ? '/cursor' : '/text', $code, $detail);
        }
        throw Failure::unavailable($code, $detail);
    }

    /** @return array{0: int, 1: string, 2: string} mk-mail's refusal as the API answers it */
    private static function refusalOf(int $status, string $error): array
    {
        return match (true) {
            $status === 400 && $error === 'invalid_cursor' => [422, 'invalid_cursor', 'The cursor is not one of this search: start again without it.'],
            $status === 400 && $error === 'too_many_words' => [422, 'too_many_words', 'A text has more than 16 words. Use fewer words.'],
            $status === 400 && $error === 'search_too_broad' => [422, 'search_too_broad', 'The words are the start of too many others. Use longer words.'],
            $status === 503 && $error === 'discovery_unavailable' => [503, 'discovery_unavailable', 'The mail server cannot search here (its mail store cannot be used).'],
            default => [503, 'mail_server_error', 'The mail server could not search the mail now. Try again later.'],
        };
    }

    /** A 503 problem written to a stream that has not begun. */
    private static function problem(StreamSink $out, int $status, string $code, string $detail): void
    {
        self::write($out, Failure::unavailable($code, $detail));
    }

    /** A refusal written to a stream that has not begun, as the API answers it elsewhere. */
    private static function write(StreamSink $out, Failure $failure): void
    {
        $out->status($failure->status);
        $out->header('Content-Type', 'application/problem+json');
        $out->header('Content-Disposition', 'inline');
        $out->write(Json::encode($failure->problem()));
    }
}
