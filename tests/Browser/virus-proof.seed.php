<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

/*
 * The virus scanning proof's own seed (slice V5, tests/Browser/README.md), run by bin/proof after seed.php: the seed
 * tenant gets the mail domain virus-proof.example.com with the mailbox one@, and the trace events mk-mail would post
 * for two received messages, one held for spam and one held for a virus (the test signature's name, no virus), and
 * for one message the mailbox sent that was refused for a virus. With the domain there, the proof's router stands in
 * for mk-mail (tests/Fakes/ProofMailServer.php). Adds the mailbox's id and the held messages' ids to the seed file.
 *
 *   php tests/Browser/virus-proof.seed.php /out/seed.json
 */

use Mailkern\Kernel\Services;
use Mailkern\Tenancy\Actor;

require dirname(__DIR__, 2) . '/vendor/autoload.php';

const NAME = 'Mailkern.Test.EICAR.UNOFFICIAL';

$file = $argv[1] ?? '/out/seed.json';
$seed = json_decode((string) file_get_contents($file), true, flags: JSON_THROW_ON_ERROR);
$services = Services::fromEnvironment();
$tenant = $services->tenantRepository()->find((string) $seed['tenant']) ?? throw new LogicException('no seed tenant');
$directory = $services->mailDirectory();
$directory->addDomain($tenant, 'virus-proof.example.com', Actor::system());
$directory->addMailbox($tenant, 'one@virus-proof.example.com', 'mailkern-proof-mailbox-password', Actor::system());
$db = $services->db();
$mailbox = (string) $db->value('SELECT public_id FROM mailboxes WHERE address = ?', ['one@virus-proof.example.com']);
$store = (string) $db->value('SELECT store_id FROM mailboxes WHERE address = ?', ['one@virus-proof.example.com']);

$now = new DateTimeImmutable('now', new DateTimeZone('UTC'));
$at = static fn (int $minutesAgo, int $s = 0): string => $now->modify("-$minutesAgo minutes")->modify("+$s seconds")->format('Y-m-d\TH:i:s\Z');
$events = [];
foreach ([1 => false, 2 => true] as $n => $virus) {
    $trace = "tr_VIRUSPROOFABCDEFGHIJKLMNOP.$n";
    array_push($events,
        (object) ['trace_id' => $trace, 'seq' => 1, 'at' => $at(30 - $n), 'event' => 'mail_from', 'address' => 'billing@sender.example', 'data' => (object) ['code' => 250]],
        (object) ['trace_id' => $trace, 'seq' => 2, 'at' => $at(30 - $n), 'event' => 'rcpt', 'address' => 'one@virus-proof.example.com', 'data' => (object) ['code' => 250]],
        (object) ['trace_id' => $trace, 'seq' => 3, 'at' => $at(30 - $n, 1), 'event' => 'virus_verdict', 'data' => (object) ($virus
            ? ['scanner' => 'clamav', 'engine' => 'ClamAV 1.5.5', 'signatures' => '28196', 'result' => 'infected', 'names' => [NAME], 'bytes' => 1450, 'took_ms' => 23, 'outcome' => 'quarantine', 'direction' => 'inbound']
            : ['scanner' => 'clamav', 'engine' => 'ClamAV 1.5.5', 'signatures' => '28196', 'result' => 'clean', 'bytes' => 1450, 'took_ms' => 19, 'outcome' => 'accept', 'direction' => 'inbound'])],
        (object) ['trace_id' => $trace, 'seq' => 4, 'at' => $at(30 - $n, 1), 'event' => 'spam_verdict', 'data' => (object) ['score' => $virus ? '0.4' : '11.5', 'outcome' => $virus ? 'accept' : 'quarantine', 'message_id' => "held-$n@sender.example"]],
        (object) ['trace_id' => $trace, 'seq' => 5, 'at' => $at(30 - $n, 2), 'event' => 'accepted', 'data' => (object) ['code' => 250, 'status' => '2.0.0', 'reason' => 'Ok']],
        (object) ['trace_id' => $trace, 'seq' => (1 << 20) + 1, 'at' => $at(30 - $n, 3), 'event' => 'quarantined', 'tenant' => $tenant->publicId,
            'data' => (object) (['mailbox' => $store, 'blob' => str_repeat((string) $n, 32), 'blob_size' => 1500, 'verdict' => 'quarantine'] + ($virus ? ['reason' => 'virus', 'names' => [NAME]] : ['reason' => 'spam']))],
    );
}
// sent by the mailbox and refused: the mailbox page counts it
$events[] = (object) ['trace_id' => 'tr_VIRUSPROOFSENTABCDEFGHIJKL.1', 'seq' => 4, 'at' => $at(10), 'event' => 'virus_verdict', 'tenant' => $tenant->publicId, 'address' => 'one@virus-proof.example.com',
    'data' => (object) ['scanner' => 'clamav', 'engine' => 'ClamAV 1.5.5', 'signatures' => '28196', 'result' => 'infected', 'names' => [NAME], 'bytes' => 1450, 'took_ms' => 21, 'outcome' => 'reject', 'direction' => 'outbound']];
$services->mailTrace()->ingest($events);

$held = array_map('strval', $db->column('SELECT public_id FROM mail_quarantine WHERE tenant_id = ? ORDER BY id', [$tenant->id]));
file_put_contents($file, json_encode($seed + ['mailbox' => $mailbox, 'held_spam' => $held[0] ?? null, 'held_virus' => $held[1] ?? null], JSON_PRETTY_PRINT));
echo 'Seeded a mailbox, a spam hold, a virus hold and a sent virus into ' . $file . "\n";
