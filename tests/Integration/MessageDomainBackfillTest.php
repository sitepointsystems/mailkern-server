<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Tests\Integration;

use Mailkern\Messages\MessageDomainBackfillTask;
use Mailkern\Tests\Support\AppTestCase;
use Mailkern\Tests\Support\SendingFixtures;

/**
 * Work item #872, slice S2: the backfill of to_domain_hash for messages sent before migration 0055. In batches, in id
 * order, resumable (the work left is the rows without a hash), leaving alone what it cannot fill and what is filled.
 */
final class MessageDomainBackfillTest extends AppTestCase
{
    use SendingFixtures;

    /** @return array{0: \Mailkern\Tenants\Tenant, 1: list<int>} a tenant and the ids of its messages, oldest first */
    private function sent(int $count): array
    {
        $tenant = $this->tenant('Acme');
        $this->readyToSend($tenant);
        $operator = $this->operatorActor();
        $to = [];
        for ($i = 0; $i < $count; $i++) {
            $to[] = "reader$i@" . ($i % 2 === 0 ? 'example.org' : 'Example.NET');
        }
        $this->sendAs($operator, $tenant, ['to' => $to]);
        $ids = array_map('intval', $this->db->column('SELECT id FROM messages WHERE tenant_id = ? ORDER BY id', [$tenant->id]));
        self::assertCount($count, $ids);
        // as before 0055: no domain hash yet
        $this->db->execute('UPDATE messages SET to_domain_hash = NULL WHERE tenant_id = ?', [$tenant->id]);
        return [$tenant, $ids];
    }

    private function task(int $batch = MessageDomainBackfillTask::BATCH, int $batches = MessageDomainBackfillTask::BATCHES): MessageDomainBackfillTask
    {
        return new MessageDomainBackfillTask($this->db, $this->services->encryptor(), $this->services->lookupHasher(), null, $batch, $batches);
    }

    public function testItFillsEveryOldMessageWithTheHashASendWouldGiveIt(): void
    {
        [$tenant] = $this->sent(4);
        $updated = array_column($this->db->rows('SELECT id, updated_at FROM messages WHERE tenant_id = ?', [$tenant->id]), 'updated_at', 'id');

        self::assertSame('filled 4, left empty 0, done', $this->task()->run($this->clock->now()));
        $org = $this->services->lookupHasher()->domain('example.org');
        $net = $this->services->lookupHasher()->domain('example.net');
        self::assertSame([$org, $net, $org, $net], array_column($this->db->rows('SELECT to_domain_hash FROM messages WHERE tenant_id = ? ORDER BY id', [$tenant->id]), 'to_domain_hash'), 'the domain is lowercased first, as on send');
        self::assertSame($updated, array_column($this->db->rows('SELECT id, updated_at FROM messages WHERE tenant_id = ?', [$tenant->id]), 'updated_at', 'id'), 'not an edit');

        // a new send has the same hash the backfill gives
        $this->sendAs($this->operatorActor(), $tenant, ['to' => ['new@example.org']]);
        self::assertSame($org, $this->db->value("SELECT to_domain_hash FROM messages WHERE tenant_id = ? ORDER BY id DESC LIMIT 1", [$tenant->id]));
    }

    public function testInBatchesAndItResumesWhereItStopped(): void
    {
        // batches of 2, 3 a run: 6 rows a run
        $count = 9;
        [$tenant, $ids] = $this->sent($count);
        $empty = fn (): int => (int) $this->db->value('SELECT COUNT(*) FROM messages WHERE tenant_id = ? AND to_domain_hash IS NULL', [$tenant->id]);

        // one run does its batches and stops; the rest stays for the next run
        self::assertSame('filled 6, left empty 0', $this->task(2, 3)->run($this->clock->now()));
        self::assertSame(3, $empty());
        self::assertNotNull($this->db->value('SELECT to_domain_hash FROM messages WHERE id = ?', [$ids[5]]));
        self::assertNull($this->db->value('SELECT to_domain_hash FROM messages WHERE id = ?', [$ids[6]]), 'in id order');

        // a restart (a new task, a new scheduler) goes on with what is left and does nothing twice
        $this->db->execute("UPDATE messages SET to_domain_hash = 'kept' WHERE id = ?", [$ids[0]]);
        self::assertSame('filled 3, left empty 0, done', $this->task(2, 3)->run($this->clock->now()));
        self::assertSame(0, $empty());
        self::assertSame('kept', $this->db->value('SELECT to_domain_hash FROM messages WHERE id = ?', [$ids[0]]), 'a filled row is never touched');
    }

    public function testWhatItCannotFillStaysEmptyAndIsNotReadAgain(): void
    {
        [$tenant, $ids] = $this->sent(3);
        // an erased recipient, and one sealed to another row (it does not decrypt here)
        $this->db->execute("UPDATE messages SET to_email_encrypted = '' WHERE id = ?", [$ids[0]]);
        $other = (string) $this->db->value('SELECT to_email_encrypted FROM messages WHERE id = ?', [$ids[2]]);
        $this->db->execute('UPDATE messages SET to_email_encrypted = ? WHERE id = ?', [$other, $ids[1]]);

        $task = $this->task();
        self::assertSame('filled 1, left empty 2, done', $task->run($this->clock->now()));
        self::assertSame([null, null], array_map(fn (int $id): mixed => $this->db->value('SELECT to_domain_hash FROM messages WHERE id = ?', [$id]), [$ids[0], $ids[1]]));
        self::assertSame('done', $task->run($this->clock->now()), 'once done it reads nothing again');
    }

    public function testTheSchedulerHasIt(): void
    {
        self::assertContains('messages.domain_backfill', $this->services->scheduler()->taskNames());
    }
}
