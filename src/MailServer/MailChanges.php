<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Db\Connection;
use Mailkern\Kernel\Clock;

/**
 * The mail server's change feed (work item #1548, slice S1; docs/MAILSERVER.md, section 1): what changed, so mk-mail
 * drops its cached answers within one poll of GET /internal/v1/changes instead of living out their TTLs.
 *
 * - **record** writes one row in the transaction of the change itself, so the change and its row commit together and
 *   a rolled-back change leaves none. A row says only what changed, never to what: mk-mail asks again for the answer.
 * - **feed** answers the rows after a cursor, in order, and never skips one. MariaDB hands out auto-increment ids at
 *   insert, not at commit: a transaction holding id 41 can commit after 42 is visible. So the walk stops at the first
 *   gap (a missing id) whose next row is younger than GAP_HOLD_SECONDS, and the cursor stays before it; 41 comes in
 *   the next answer. A gap older than that was a rolled-back insert and is passed over.
 * - **reset**: a cursor beyond the head (a database restored, the table rebuilt) or before the oldest row kept
 *   (pruned) answers `reset` and the head; mk-mail then drops every cached answer, the safe way round.
 * - **prune** removes rows older than KEEP_HOURS, every hour, and always keeps the newest row, so the head survives.
 */
final class MailChanges
{
    public const string MAILBOX_CREDENTIALS = 'mailbox.credentials';
    public const string MAILBOX_ACCESS = 'mailbox.access';
    public const string MAILBOX_CHANGED = 'mailbox.changed';
    public const string MAILBOX_CREATED = 'mailbox.created';
    public const string MAILBOX_DELETED = 'mailbox.deleted';
    public const string MAILBOX_RESTORED = 'mailbox.restored';
    public const string ALIAS_ADDED = 'alias.added';
    public const string DOMAIN_CHANGED = 'domain.changed';
    public const string DKIM_CHANGED = 'dkim.changed';
    public const string TENANT_CHANGED = 'tenant.changed';
    public const string SHARING_CHANGED = 'sharing.changed';

    /**
     * Every kind, with what its row names besides the tenant's store id: the mailbox's store id, the domain, the
     * address. Required where true, never set where false.
     */
    public const array KINDS = [
        self::MAILBOX_CREDENTIALS => ['mailbox' => true, 'domain' => false, 'address' => false],
        self::MAILBOX_ACCESS => ['mailbox' => true, 'domain' => false, 'address' => false],
        self::MAILBOX_CHANGED => ['mailbox' => true, 'domain' => false, 'address' => false],
        self::MAILBOX_CREATED => ['mailbox' => true, 'domain' => false, 'address' => true],
        self::MAILBOX_DELETED => ['mailbox' => true, 'domain' => false, 'address' => false],
        self::MAILBOX_RESTORED => ['mailbox' => true, 'domain' => false, 'address' => false],
        self::ALIAS_ADDED => ['mailbox' => true, 'domain' => false, 'address' => true],
        self::DOMAIN_CHANGED => ['mailbox' => false, 'domain' => true, 'address' => false],
        self::DKIM_CHANGED => ['mailbox' => false, 'domain' => true, 'address' => false],
        self::TENANT_CHANGED => ['mailbox' => false, 'domain' => false, 'address' => false],
        self::SHARING_CHANGED => ['mailbox' => false, 'domain' => false, 'address' => false],
    ];

    /** A gap whose next row is younger than this may be a transaction that has not committed yet: the walk waits. */
    public const int GAP_HOLD_SECONDS = 10;
    public const int MAX_LIMIT = 500;
    public const int KEEP_HOURS = 24;
    public const int PRUNE_BATCH = 50000;

    private const string STORE_ID = '/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/';
    private const string DOMAIN = '/^(?=.{1,253}$)[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$/';

    public function __construct(private readonly Connection $db, private readonly Clock $clock)
    {
    }

    /**
     * Records one change, inside the transaction that makes it (a call outside one is a programming error: the row
     * could commit without its change, or the change without its row). Returns the row's id.
     */
    public function record(string $kind, string $tenantStoreId, ?string $mailboxStoreId = null, ?string $domain = null, ?string $address = null): int
    {
        $shape = self::KINDS[$kind] ?? throw new \InvalidArgumentException("No such change kind: $kind");
        if (!$this->db->inTransaction()) {
            throw new \LogicException('A mail change is recorded inside the transaction of the change itself.');
        }
        if (preg_match(self::STORE_ID, $tenantStoreId) !== 1) {
            throw new \InvalidArgumentException('A mail change names its tenant by the tenant\'s mail store id.');
        }
        if ($shape['mailbox'] !== ($mailboxStoreId !== null) || ($mailboxStoreId !== null && preg_match(self::STORE_ID, $mailboxStoreId) !== 1)) {
            throw new \InvalidArgumentException($shape['mailbox'] ? "A $kind change names its mailbox by its store id." : "A $kind change names no mailbox.");
        }
        if ($shape['domain'] !== ($domain !== null) || ($domain !== null && preg_match(self::DOMAIN, $domain) !== 1)) {
            throw new \InvalidArgumentException($shape['domain'] ? "A $kind change names its domain, in lower case." : "A $kind change names no domain.");
        }
        if ($shape['address'] !== ($address !== null) || ($address !== null && !self::isAddress($address))) {
            throw new \InvalidArgumentException($shape['address'] ? "A $kind change names its address, in lower case." : "A $kind change names no address.");
        }
        return $this->db->insert('mail_changes', [
            'kind' => $kind,
            'tenant_store_id' => $tenantStoreId,
            'mailbox_store_id' => $mailboxStoreId,
            'domain' => $domain,
            'address' => $address,
            'created_at' => $this->db->now(),
        ]);
    }

    /**
     * The changes after $after (a cursor, or null for `latest`: no changes and the head to start from), at most
     * $limit of them.
     *
     * @return array{changes: list<array{id: int, kind: string, tenant_store_id: string, mailbox_store_id: ?string, domain: ?string, address: ?string}>, next_cursor: int, more: bool, reset: bool}
     */
    public function feed(?int $after, int $limit = self::MAX_LIMIT): array
    {
        if ($limit < 1 || $limit > self::MAX_LIMIT) {
            throw new \InvalidArgumentException('limit is 1 to ' . self::MAX_LIMIT . '.');
        }
        $ends = $this->db->row('SELECT MIN(id) AS oldest, MAX(id) AS newest FROM mail_changes');
        $oldest = (int) ($ends['oldest'] ?? 0);
        $newest = (int) ($ends['newest'] ?? 0);
        if ($after === null || $after > $newest || ($oldest > 0 && $after < $oldest - 1)) {
            return ['changes' => [], 'next_cursor' => $this->head(), 'more' => false, 'reset' => $after !== null];
        }
        return $this->walk($after, $limit);
    }

    /** Removes the rows older than KEEP_HOURS, at most PRUNE_BATCH, never the newest row. Returns how many went. */
    public function prune(\DateTimeImmutable $now): int
    {
        $newest = (int) ($this->db->value('SELECT MAX(id) FROM mail_changes') ?? 0);
        if ($newest === 0) {
            return 0;
        }
        return $this->db->execute(
            'DELETE FROM mail_changes WHERE created_at < ? AND id < ? ORDER BY id LIMIT ' . self::PRUNE_BATCH,
            [$this->db->format($now->modify('-' . self::KEEP_HOURS . ' hours')), $newest],
        );
    }

    /**
     * The cursor to start from: the last row before any gap that may still be filled. It walks from the newest row
     * older than GAP_HOLD_SECONDS, since a gap before that one is no longer held, and never from before the oldest
     * row kept: the ids below it were pruned, not a gap (a head below it would answer reset again and again).
     */
    private function head(): int
    {
        $settled = (int) ($this->db->value('SELECT MAX(id) FROM mail_changes WHERE created_at <= ?', [$this->holdSince()]) ?? 0);
        $oldest = (int) ($this->db->value('SELECT MIN(id) FROM mail_changes') ?? 0);
        $cursor = max($settled, $oldest - 1);
        do {
            $page = $this->walk($cursor, self::MAX_LIMIT);
            $cursor = $page['next_cursor'];
        } while ($page['more']);
        return $cursor;
    }

    /** @return array{changes: list<array{id: int, kind: string, tenant_store_id: string, mailbox_store_id: ?string, domain: ?string, address: ?string}>, next_cursor: int, more: bool, reset: false} */
    private function walk(int $after, int $limit): array
    {
        $rows = $this->db->rows(
            'SELECT id, kind, tenant_store_id, mailbox_store_id, domain, address, created_at FROM mail_changes WHERE id > ? ORDER BY id LIMIT ' . ($limit + 1),
            [$after],
        );
        $holdSince = $this->holdSince();
        $changes = [];
        $cursor = $after;
        $held = false;
        foreach ($rows as $row) {
            $id = (int) $row['id'];
            if (count($changes) === $limit) {
                break;
            }
            // a gap before a young row may be an insert that has not committed yet: wait for it
            if ($id !== $cursor + 1 && (string) $row['created_at'] > $holdSince) {
                $held = true;
                break;
            }
            $changes[] = [
                'id' => $id,
                'kind' => (string) $row['kind'],
                'tenant_store_id' => (string) $row['tenant_store_id'],
                'mailbox_store_id' => $row['mailbox_store_id'] === null ? null : (string) $row['mailbox_store_id'],
                'domain' => $row['domain'] === null ? null : (string) $row['domain'],
                'address' => $row['address'] === null ? null : (string) $row['address'],
            ];
            $cursor = $id;
        }
        return ['changes' => $changes, 'next_cursor' => $cursor, 'more' => !$held && count($rows) > $limit, 'reset' => false];
    }

    /** Rows created after this moment are young: a gap before one of them is held. */
    private function holdSince(): string
    {
        return $this->db->format($this->clock->now()->modify('-' . self::GAP_HOLD_SECONDS . ' seconds'));
    }

    private static function isAddress(string $address): bool
    {
        $at = strrpos($address, '@');
        return $at !== false && $at > 0 && strlen($address) <= 254 && $address === strtolower($address)
            && preg_match('/^[^\x00-\x20\x7f@]+$/', substr($address, 0, $at)) === 1
            && preg_match(self::DOMAIN, substr($address, $at + 1)) === 1;
    }
}
