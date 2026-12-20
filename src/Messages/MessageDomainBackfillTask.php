<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Messages;

use Mailkern\Db\Connection;
use Mailkern\Jobs\ScheduledTask;
use Mailkern\Kernel\Logger;
use Mailkern\Shared\Crypto\CryptoException;
use Mailkern\Shared\Crypto\Encryptor;
use Mailkern\Shared\Crypto\LookupHasher;
use Mailkern\Shared\Email;

/**
 * messages.domain_backfill (work item #872, slice S2): fills to_domain_hash (migration 0055) for the messages sent
 * before it, so the search by a recipient's domain finds them too. A message sent since 0055 has it from its send.
 *
 * - **In batches:** every minute, at most BATCHES batches of BATCH rows, in id order, each batch in its own short
 *   transaction-free pass of one UPDATE per row (`… AND to_domain_hash IS NULL`, so a row filled meanwhile is left
 *   alone). updated_at does not change: the hash is a search index of what the row already holds, not an edit.
 * - **Resumable:** what is done is what has a hash, so the work left is always the rows without one; a restart, a
 *   deploy or a crash between batches loses nothing and does nothing twice. Within a run of the scheduler the task
 *   keeps its place ($after), so a row it cannot fill is not read again every minute.
 * - **Rows it leaves empty:** an erased message (its recipient is gone), a recipient that does not decrypt, and an
 *   address without a domain. They stay NULL and are simply not found by a domain search, as before. Each is counted
 *   in the run's summary; the address itself is never logged.
 * - **Done:** once a pass over the table finds nothing left, the task does nothing until the scheduler starts again.
 */
final class MessageDomainBackfillTask implements ScheduledTask
{
    public const int BATCH = 500;
    public const int BATCHES = 10;

    private int $after = 0;
    private bool $done = false;

    public function __construct(
        private readonly Connection $db,
        private readonly Encryptor $encryptor,
        private readonly LookupHasher $hasher,
        private readonly ?Logger $logger = null,
        private readonly int $batch = self::BATCH,
        private readonly int $batches = self::BATCHES,
    ) {
    }

    public function name(): string
    {
        return 'messages.domain_backfill';
    }

    public function intervalSeconds(): int
    {
        return 60;
    }

    public function run(\DateTimeImmutable $now): string
    {
        if ($this->done) {
            return 'done';
        }
        $filled = 0;
        $left = 0;
        for ($i = 0; $i < $this->batches; $i++) {
            $rows = $this->db->rows(
                'SELECT id, public_id, to_email_encrypted FROM messages WHERE id > ? AND to_domain_hash IS NULL ORDER BY id LIMIT ' . max(1, $this->batch),
                [$this->after],
            );
            if ($rows === []) {
                $this->done = true;
                break;
            }
            foreach ($rows as $row) {
                $this->after = (int) $row['id'];
                $hash = $this->hashOf((string) $row['to_email_encrypted'], (string) $row['public_id']);
                if ($hash === null) {
                    $left++;
                    continue;
                }
                $filled += $this->db->execute('UPDATE messages SET to_domain_hash = ? WHERE id = ? AND to_domain_hash IS NULL', [$hash, (int) $row['id']]);
            }
        }
        $summary = "filled $filled, left empty $left" . ($this->done ? ', done' : '');
        if ($left > 0) {
            $this->logger?->warning('messages without a recipient domain hash left empty', ['task' => $this->name(), 'count' => $left]);
        }
        return $summary;
    }

    /** The keyed hash of the recipient's domain, or null when the row has no address to take it from. */
    private function hashOf(string $sealed, string $publicId): ?string
    {
        if ($sealed === '') {
            return null;
        }
        try {
            $to = $this->encryptor->decrypt($sealed, $publicId);
        } catch (CryptoException) {
            return null;
        }
        $domain = Email::domain(Email::canonical($to) ?? strtolower(trim($to)));
        return $domain === '' ? null : $this->hasher->domain($domain);
    }
}
