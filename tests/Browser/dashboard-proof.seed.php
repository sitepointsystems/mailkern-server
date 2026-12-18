<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

/*
 * The tenant dashboard proof's own seed (work item #738, tests/Browser/README.md), run by bin/proof after seed.php.
 * The seed tenant (Acme) gets 14 days of sending in the usage counters, an SES connection without a key (so the
 * health tile has something to check), the mail domain dash-proof.example.com with four mailboxes (one paused, one
 * paused for sending), and the trace of three received messages (one quarantined); an owner and a viewer of Acme
 * with a session each. A second tenant, "Initech", is empty, with an owner of its own, for Get started. Every
 * person is mailkern-proof-…@example.com and the password is thrown away with the run.
 *
 *   php tests/Browser/dashboard-proof.seed.php /out/seed.json
 */

use Mailkern\Kernel\Services;
use Mailkern\Tenancy\Actor;

// The autoloader only: tests/bootstrap.php would drop the database seed.php just filled.
require dirname(__DIR__, 2) . '/vendor/autoload.php';

$file = $argv[1] ?? '/out/seed.json';
$seed = json_decode((string) file_get_contents($file), true, flags: JSON_THROW_ON_ERROR);
$services = Services::fromEnvironment();
$system = Actor::system();
$password = 'proof only, thrown away';
$db = $services->db();

$acme = $services->tenantRepository()->find((string) $seed['tenant']) ?? throw new LogicException('no seed tenant');
$initech = $services->tenantService()->create($system, ['name' => 'Initech']);

// 14 days of sending, today last (UTC): accepted, delivered, a few bounces and one complaint.
$today = new DateTimeImmutable('today', new DateTimeZone('UTC'));
$pattern = [120, 180, 90, 0, 0, 240, 310, 280, 260, 30, 0, 350, 420, 75];
foreach ($pattern as $i => $accepted) {
    $day = $today->modify('-' . (13 - $i) . ' day')->format('Y-m-d');
    $metrics = ['messages_accepted' => $accepted, 'messages_delivered' => max(0, $accepted - intdiv($accepted, 25)), 'messages_bounced' => intdiv($accepted, 30), 'messages_complained' => $i === 12 ? 1 : 0];
    foreach ($metrics as $metric => $count) {
        if ($count > 0) {
            $db->execute('INSERT INTO usage_daily (tenant_id, day, metric, count) VALUES (?, ?, ?, ?) ON DUPLICATE KEY UPDATE count = VALUES(count)', [$acme->id, $day, $metric, $count]);
        }
    }
}
$services->tenantService()->update($system, $acme->publicId, $services->tenantService()->get($system, $acme->publicId)->version, ['limits' => ['daily_messages' => 500]]);

// An SES connection without a key: "Needs a key", with Check now.
$services->sesConnectionService()->create($system, $acme->publicId, ['name' => 'Production, Ireland', 'region' => 'eu-west-1']);

// A mail domain with four mailboxes, one paused and one paused for sending.
$directory = $services->mailDirectory();
$directory->addDomain($acme, 'dash-proof.example.com', $system);
foreach (['info', 'sales', 'support', 'newsletter'] as $local) {
    $directory->addMailbox($acme, "$local@dash-proof.example.com", 'mailkern-proof-mailbox-password', $system, 5_000_000, null, ['imap', 'smtp']);
}
$db->execute("UPDATE mailboxes SET state = 'paused' WHERE address = 'sales@dash-proof.example.com'");
$db->execute("UPDATE mailboxes SET sending_paused_at = UTC_TIMESTAMP(3), sending_paused_reason = 'It wrote to more than 200 new recipients in an hour.' WHERE address = 'newsletter@dash-proof.example.com'");
$acme = $services->tenantRepository()->find((string) $seed['tenant']) ?? throw new LogicException('no seed tenant');
$store = (string) $db->value('SELECT store_id FROM mailboxes WHERE address = ?', ['info@dash-proof.example.com']);

// Three received messages: accepted, quarantined and refused.
$now = $today->modify('+8 hours');
$events = [];
foreach (['1' => ['accepted', 'friend@example.net'], '2' => ['quarantine', 'offers@example.org'], '3' => ['reject', 'bulk@example.org']] as $n => [$outcome, $sender]) {
    $trace = "tr_DASHPROOFABCDEFGHIJKLMNOPQ.$n";
    $at = $now->modify("+$n minutes")->format('Y-m-d\TH:i:s\Z');
    $events[] = ['trace_id' => $trace, 'seq' => 1, 'at' => $at, 'event' => 'mail_from', 'address' => $sender, 'data' => (object) []];
    $events[] = ['trace_id' => $trace, 'seq' => 2, 'at' => $at, 'event' => 'rcpt', 'address' => 'info@dash-proof.example.com', 'data' => (object) ['code' => 250]];
    if ($outcome !== 'accepted') {
        $events[] = ['trace_id' => $trace, 'seq' => 3, 'at' => $at, 'event' => 'spam_verdict', 'data' => (object) ['score' => '14.0', 'outcome' => $outcome]];
    }
    if ($outcome === 'reject') {
        $events[] = ['trace_id' => $trace, 'seq' => 4, 'at' => $at, 'event' => 'rejected', 'data' => (object) ['code' => 550, 'status' => '5.7.1', 'reason' => 'spam']];
    } else {
        $events[] = ['trace_id' => $trace, 'seq' => 4, 'at' => $at, 'event' => 'accepted', 'data' => (object) ['code' => 250]];
        $events[] = $outcome === 'quarantine'
            ? ['trace_id' => $trace, 'seq' => (1 << 20) + 1, 'at' => $at, 'event' => 'quarantined', 'tenant' => $acme->publicId, 'data' => (object) ['mailbox' => $store, 'blob' => str_repeat('b', 32), 'blob_size' => 9200, 'verdict' => 'quarantine']]
            : ['trace_id' => $trace, 'seq' => (1 << 20) + 1, 'at' => $at, 'event' => 'stored', 'tenant' => $acme->publicId, 'data' => (object) ['mailbox' => $store, 'folder' => 'INBOX', 'uid' => 1, 'blob_size' => 2000]];
    }
}
$decoded = json_decode((string) json_encode($events, JSON_UNESCAPED_SLASHES), false);
$result = $services->mailTrace()->ingest(is_array($decoded) ? $decoded : []);
if ($result['skipped'] !== 0) {
    fwrite(STDERR, "{$result['skipped']} trace events were not valid.\n");
    exit(1);
}

$sessions = [];
$people = [
    'owner' => ['Owen Owner', $acme->publicId, 'owner'],
    'viewer' => ['Vera Viewer', $acme->publicId, 'viewer'],
    'empty_owner' => ['Ivy Initech', $initech->publicId, 'owner'],
];
foreach ($people as $key => [$name, $tenant, $role]) {
    $email = 'mailkern-proof-' . str_replace('_', '-', $key) . '@example.com';
    $services->userService()->create($system, ['email' => $email, 'name' => $name, 'password' => $password]);
    $services->membershipService()->create($system, $tenant, ['email' => $email, 'role' => $role]);
    $sessions[$key] = $services->sessionAuth()->signIn($email, $password, '10.0.2.' . (count($sessions) + 1), 'Proof browser ' . $key)['token'];
}
file_put_contents($file, json_encode($seed + ['sessions' => $sessions, 'empty' => $initech->publicId], JSON_PRETTY_PRINT));
echo 'Seeded the dashboard proof into ' . $file . "\n";
