<?php

declare(strict_types=1);

namespace Mailkern\Suppressions;

use Mailkern\Db\Connection;
use Mailkern\Db\ResourceRepository;
use Mailkern\Kernel\Clock;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Shared\Crypto\Encryptor;
use Mailkern\Tenancy\Actor;

/**
 * The SQL of suppressions. The address is never stored in clear: email_hash finds it, email_encrypted shows
 * it, sealed to the row's public id. Reads decrypt; nothing else in Mailkern touches the ciphertext.
 *
 * @extends ResourceRepository<Suppression>
 */
final class SuppressionRepository extends ResourceRepository
{
    public const string PREFIX = 'sup';

    public function __construct(Connection $db, Clock $clock, private readonly Encryptor $encryptor)
    {
        parent::__construct($db, $clock);
    }

    protected function table(): string
    {
        return 'suppressions';
    }

    protected function prefix(): string
    {
        return self::PREFIX;
    }

    protected function tenantScoped(): bool
    {
        return true;
    }

    /** Free text matches the note, reason, source and id; an address is matched exactly by its hash (the service). */
    protected function searchColumns(): array
    {
        return ['note', 'reason', 'source', 'public_id'];
    }

    protected function hydrate(array $row): object
    {
        $email = null;
        if ((string) $row['email_encrypted'] !== '') {
            try {
                $email = $this->encryptor->decrypt((string) $row['email_encrypted'], (string) $row['public_id']);
            } catch (CryptoException) {
                $email = null;
            }
        }
        return Suppression::fromRow($row, $email);
    }

    public function byId(int $id): ?Suppression
    {
        $row = $this->db->row('SELECT * FROM suppressions WHERE id = ?', [$id]);
        return $row === null ? null : $this->hydrate($row);
    }

    /** The tenant's live suppression of this address, locked when $lock (inside a transaction). */
    public function liveByHash(int $tenantId, string $emailHash, bool $lock = false): ?Suppression
    {
        $row = $this->db->row('SELECT * FROM suppressions WHERE tenant_id = ? AND live_email_hash = ?' . ($lock ? ' FOR UPDATE' : ''), [$tenantId, $emailHash]);
        return $row === null ? null : $this->hydrate($row);
    }

    /**
     * The reasons this address is suppressed for in the tenant: none, or the one of its live row. A plain
     * indexed read, so the dispatcher can ask inside its own transaction.
     *
     * @return list<string>
     */
    public function activeReasons(int $tenantId, string $emailHash): array
    {
        return array_map('strval', $this->db->column('SELECT reason FROM suppressions WHERE tenant_id = ? AND live_email_hash = ?', [$tenantId, $emailHash]));
    }

    /** Whether a live suppression of the tenant other than $exceptId has this address. */
    public function liveHashTaken(int $tenantId, string $emailHash, int $exceptId = 0): bool
    {
        return (int) $this->db->value('SELECT COUNT(*) FROM suppressions WHERE tenant_id = ? AND live_email_hash = ? AND id <> ?', [$tenantId, $emailHash, $exceptId]) > 0;
    }

    /**
     * Which of these hashes the tenant already suppresses (live rows), for an import.
     *
     * @param list<string> $hashes
     * @return array<string, true>
     */
    public function liveHashes(int $tenantId, array $hashes): array
    {
        $found = [];
        foreach (array_chunk(array_values(array_unique($hashes)), 500) as $chunk) {
            $marks = implode(',', array_fill(0, count($chunk), '?'));
            foreach ($this->db->column("SELECT live_email_hash FROM suppressions WHERE tenant_id = ? AND live_email_hash IN ($marks)", array_merge([$tenantId], $chunk)) as $hash) {
                $found[(string) $hash] = true;
            }
        }
        return $found;
    }

    /**
     * A new live suppression. The address is encrypted with the row's public id as context, so the row is
     * inserted first and sealed in the same transaction.
     */
    public function add(int $tenantId, string $canonicalEmail, string $emailHash, string $reason, string $source, string $note, Actor $actor): Suppression
    {
        $created = $this->create([
            'email_hash' => $emailHash,
            'email_encrypted' => '',
            'reason' => $reason,
            'source' => $source,
            'note' => $note,
        ], $actor, $tenantId);
        $this->db->update('suppressions', ['email_encrypted' => $this->encryptor->encrypt($canonicalEmail, $created->publicId)], ['id' => $created->id]);
        return $this->byId($created->id) ?? throw new \LogicException('Inserted suppression not found.');
    }

    /**
     * add(), or null when another request suppressed the address first (the live unique key refused the
     * insert). Runs in a savepoint, so the caller's transaction carries on either way.
     */
    public function addUnlessLive(int $tenantId, string $canonicalEmail, string $emailHash, string $reason, string $source, string $note, Actor $actor): ?Suppression
    {
        try {
            return $this->db->transaction(fn (): Suppression => $this->add($tenantId, $canonicalEmail, $emailHash, $reason, $source, $note, $actor));
        } catch (\PDOException $e) {
            if ((int) ($e->errorInfo[1] ?? 0) === 1062) {
                return null;
            }
            throw $e;
        }
    }

    /**
     * Every suppression of the tenant in a state (active, deleted or all), oldest first, for an export.
     *
     * @return list<Suppression>
     */
    public function allOf(int $tenantId, string $state, int $limit): array
    {
        $where = match ($state) {
            'deleted' => ' AND deleted_at IS NOT NULL',
            'all' => '',
            default => ' AND deleted_at IS NULL',
        };
        $rows = $this->db->rows('SELECT * FROM suppressions WHERE tenant_id = ?' . $where . ' ORDER BY id LIMIT ' . max(1, $limit), [$tenantId]);
        return array_map(fn (array $r): Suppression => $this->hydrate($r), $rows);
    }

    public function countOf(int $tenantId, string $state): int
    {
        $where = match ($state) {
            'deleted' => ' AND deleted_at IS NOT NULL',
            'all' => '',
            default => ' AND deleted_at IS NULL',
        };
        return (int) $this->db->value('SELECT COUNT(*) FROM suppressions WHERE tenant_id = ?' . $where, [$tenantId]);
    }
}
