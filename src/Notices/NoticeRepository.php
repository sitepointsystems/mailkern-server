<?php

declare(strict_types=1);

namespace Mailkern\Notices;

use Mailkern\Db\Connection;
use Mailkern\Db\Page;
use Mailkern\Kernel\Clock;
use Mailkern\Kernel\Ids;

/** The notices table (work item #304). Every read names its tenant. */
final class NoticeRepository
{
    public function __construct(private readonly Connection $db, private readonly Clock $clock)
    {
    }

    /**
     * A new open notice, unless the same subject already has an open one of the same kind (one notice per
     * endpoint while it stays disabled): then that one.
     *
     * @return array{notice: Notice, created: bool}
     */
    public function open(int $tenantId, string $kind, string $subjectType, string $subjectPublicId, string $title, string $body): array
    {
        $existing = $this->db->row('SELECT * FROM notices WHERE tenant_id = ? AND subject_type = ? AND subject_public_id = ? AND kind = ? AND state = ? ORDER BY id DESC LIMIT 1 FOR UPDATE', [$tenantId, $subjectType, $subjectPublicId, $kind, 'open']);
        if ($existing !== null) {
            return ['notice' => Notice::fromRow($existing), 'created' => false];
        }
        $now = $this->db->now();
        $publicId = Ids::make(Notice::PREFIX, $this->clock->now());
        $this->db->insert('notices', [
            'public_id' => $publicId,
            'tenant_id' => $tenantId,
            'kind' => $kind,
            'subject_type' => $subjectType,
            'subject_public_id' => $subjectPublicId,
            'title' => mb_substr($title, 0, 200),
            'body' => mb_substr($body, 0, 1000),
            'state' => 'open',
            'email_state' => 'pending',
            'created_at' => $now,
            'updated_at' => $now,
        ]);
        return ['notice' => $this->byPublicId($tenantId, $publicId) ?? throw new \LogicException('The notice was not stored.'), 'created' => true];
    }

    public function byPublicId(int $tenantId, string $publicId): ?Notice
    {
        $row = $this->db->row('SELECT * FROM notices WHERE tenant_id = ? AND public_id = ?', [$tenantId, $publicId]);
        return $row === null ? null : Notice::fromRow($row);
    }

    public function byId(int $id): ?Notice
    {
        $row = $this->db->row('SELECT * FROM notices WHERE id = ?', [$id]);
        return $row === null ? null : Notice::fromRow($row);
    }

    /** Newest first; $state null for every state. */
    public function list(int $tenantId, int $limit, ?string $cursor, ?string $state): Page
    {
        $where = ['tenant_id = ?'];
        $params = [$tenantId];
        if ($state !== null) {
            $where[] = 'state = ?';
            $params[] = $state;
        }
        if ($cursor !== null) {
            $where[] = 'public_id < ?';
            $params[] = $cursor;
        }
        $rows = $this->db->rows('SELECT * FROM notices WHERE ' . implode(' AND ', $where) . ' ORDER BY public_id DESC LIMIT ' . ($limit + 1), $params);
        $next = null;
        if (count($rows) > $limit) {
            array_pop($rows);
            $next = (string) $rows[count($rows) - 1]['public_id'];
        }
        return new Page(array_map(static fn (array $r): Notice => Notice::fromRow($r), $rows), $next);
    }

    /** Close an open notice: dismissed by a person, or resolved by Mailkern. False when it was not open. */
    public function close(int $id, string $state, string $byLabel): bool
    {
        $now = $this->db->now();
        return $this->db->execute("UPDATE notices SET state = ?, closed_at = ?, closed_by_label = ?, updated_at = ? WHERE id = ? AND state = 'open'", [$state, $now, mb_substr($byLabel, 0, 255), $now, $id]) === 1;
    }

    /** @return list<Notice> the open notices about one subject */
    public function openFor(int $tenantId, string $subjectType, string $subjectPublicId): array
    {
        return array_map(static fn (array $r): Notice => Notice::fromRow($r), $this->db->rows("SELECT * FROM notices WHERE tenant_id = ? AND subject_type = ? AND subject_public_id = ? AND state = 'open'", [$tenantId, $subjectType, $subjectPublicId]));
    }

    /** The tenant's newest notice of $kind, in any state (#1550: a storage crossing's notice). */
    public function newestOf(int $tenantId, string $kind): ?Notice
    {
        $row = $this->db->row('SELECT * FROM notices WHERE tenant_id = ? AND kind = ? ORDER BY id DESC LIMIT 1 FOR UPDATE', [$tenantId, $kind]);
        return $row === null ? null : Notice::fromRow($row);
    }

    public function recordEmail(int $id, string $state, string $note): void
    {
        $this->db->execute('UPDATE notices SET email_state = ?, email_note = ?, updated_at = ? WHERE id = ?', [$state, mb_substr($note, 0, 255), $this->db->now(), $id]);
    }
}
