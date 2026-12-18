<?php

declare(strict_types=1);

/*
 * The mail traces proof's own seed (M5.4, tests/Browser/README.md), run by bin/proof after seed.php: the seed
 * tenant gets the mail domain trace-proof.example.com with the mailbox one@, and the mail server's trace of one
 * connection that brought three messages: one tagged as spam and stored in Junk (with SPF, DKIM, DMARC and the
 * rules that scored), one quarantined, and one refused at DATA. The events go in through MailTrace::ingest, the
 * code POST /internal/v1/trace-events runs. Adds the trace ids to the seed file.
 *
 *   php tests/Browser/mail-traces-proof.seed.php /out/seed.json
 */

use Mailkern\Kernel\Services;
use Mailkern\Tenancy\Actor;

// The autoloader only: tests/bootstrap.php would drop the database seed.php just filled.
require dirname(__DIR__, 2) . '/vendor/autoload.php';

$file = $argv[1] ?? '/out/seed.json';
$seed = json_decode((string) file_get_contents($file), true, flags: JSON_THROW_ON_ERROR);
$services = Services::fromEnvironment();
$tenant = $services->tenantRepository()->find((string) $seed['tenant']) ?? throw new LogicException('no seed tenant');
$directory = $services->mailDirectory();
$directory->addDomain($tenant, 'trace-proof.example.com', Actor::system());
$directory->addMailbox($tenant, 'one@trace-proof.example.com', 'mailkern-proof-mailbox-password', Actor::system(), 5_000_000, null, ['imap', 'smtp']);
$tenant = $services->tenantRepository()->find((string) $seed['tenant']) ?? throw new LogicException('no seed tenant');
$store = (string) $services->db()->value('SELECT store_id FROM mailboxes WHERE tenant_id = ? AND address = ?', [$tenant->id, 'one@trace-proof.example.com']);

$conn = 'tr_PROOFABCDEFGHIJKLMNOPQRSTU';
$e = static fn (string $trace, int $seq, string $at, string $event, array $data = [], string $address = '', string $hint = ''): array
    => array_filter(['trace_id' => $trace, 'seq' => $seq, 'at' => $at, 'event' => $event, 'tenant' => $hint, 'address' => $address], static fn ($v): bool => $v !== '') + ['data' => (object) $data];
$checks = static fn (string $trace, int $from, string $domain): array => [
    $e($trace, $from, '2026-12-07T09:00:01.100Z', 'spf', ['result' => 'pass', 'identity' => 'mailfrom', 'domain' => $domain, 'mechanism' => 'ip4:192.0.2.0/24', 'lookups' => 1, 'void_lookups' => 0]),
    $e($trace, $from + 1, '2026-12-07T09:00:01.200Z', 'dkim', ['signatures' => [['domain' => $domain, 'selector' => 's1', 'algorithm' => 'rsa-sha256', 'result' => 'pass', 'reason' => '']]]),
    $e($trace, $from + 2, '2026-12-07T09:00:01.300Z', 'dmarc', ['results' => [['result' => 'pass', 'from_domain' => $domain, 'policy_domain' => $domain, 'org_domain' => $domain, 'policy' => 'quarantine', 'disposition' => 'none', 'spf_aligned' => true, 'dkim_aligned' => true, 'reason' => '']], 'lookups' => 1]),
];
$thresholds = ['tag' => '5', 'quarantine' => '10', 'reject' => '15'];
$events = [
    $e($conn, 1, '2026-12-07T09:00:00Z', 'connected', ['remote_ip' => '192.0.2.25', 'remote_port' => 51515, 'listener' => 'smtp', 'tls' => false]),
    $e($conn, 2, '2026-12-07T09:00:00.050Z', 'helo', ['name' => 'mx.example.net', 'esmtp' => true]),
    $e($conn, 3, '2026-12-07T09:00:00.100Z', 'tls', ['version' => 'TLS 1.3', 'cipher' => 'TLS_AES_128_GCM_SHA256', 'sni' => 'mx.trace-proof.example.com']),
    // .1 tagged and stored in Junk
    $e("$conn.1", 1, '2026-12-07T09:00:01Z', 'mail_from', ['body' => '8BITMIME', 'declared_size' => 4096], 'newsletter@example.net'),
    ...$checks("$conn.1", 2, 'example.net'),
    $e("$conn.1", 5, '2026-12-07T09:00:01.400Z', 'rcpt', ['code' => 250, 'status' => '2.1.5'], 'one@trace-proof.example.com'),
    $e("$conn.1", 6, '2026-12-07T09:00:01.500Z', 'rcpt', ['code' => 550, 'status' => '5.1.1', 'reason' => 'no such user'], 'old@trace-proof.example.com'),
    $e("$conn.1", 7, '2026-12-07T09:00:02Z', 'data_received', ['size' => 3900]),
    $e("$conn.1", 8, '2026-12-07T09:00:02.100Z', 'spam_verdict', ['score' => '7.2', 'rules' => [['rule' => 'BAYES_HIGH', 'score' => '4.0'], ['rule' => 'HTML_ONLY', 'score' => '1.7'], ['rule' => 'MISSING_DATE', 'score' => '1.5']], 'outcome' => 'tag', 'thresholds' => $thresholds, 'header_fields' => 12, 'defects' => ['missing Date'], 'message_id' => 'weekly-49@example.net']),
    $e("$conn.1", 9, '2026-12-07T09:00:02.200Z', 'accepted', ['code' => 250, 'status' => '2.0.0', 'reason' => "queued as $conn.1"]),
    $e("$conn.1", 10, '2026-12-07T09:00:02.300Z', 'stored', ['mailbox' => $store, 'folder' => 'Junk', 'uid' => 3, 'blob_size' => 4000], hint: (string) $tenant->publicId),
    // .2 quarantined
    $e("$conn.2", 1, '2026-12-07T09:00:03Z', 'mail_from', [], 'offers@example.org'),
    $e("$conn.2", 2, '2026-12-07T09:00:03.100Z', 'rcpt', ['code' => 250, 'status' => '2.1.5'], 'one@trace-proof.example.com'),
    $e("$conn.2", 3, '2026-12-07T09:00:03.200Z', 'data_received', ['size' => 9100]),
    $e("$conn.2", 4, '2026-12-07T09:00:03.300Z', 'spam_verdict', ['score' => '12.0', 'rules' => [['rule' => 'URIBL_BLOCKED', 'score' => '8.0'], ['rule' => 'FREEMAIL_FORGED', 'score' => '4.0']], 'outcome' => 'quarantine', 'thresholds' => $thresholds, 'header_fields' => 8, 'defects' => [], 'message_id' => 'offer-1@example.org']),
    $e("$conn.2", 5, '2026-12-07T09:00:03.400Z', 'accepted', ['code' => 250, 'status' => '2.0.0', 'reason' => "queued as $conn.2"]),
    $e("$conn.2", 6, '2026-12-07T09:00:03.500Z', 'quarantined', ['mailbox' => $store, 'blob' => 'b1', 'blob_size' => 9200], hint: (string) $tenant->publicId),
    // .3 refused
    $e("$conn.3", 1, '2026-12-07T09:00:04Z', 'mail_from', [], 'bulk@example.org'),
    $e("$conn.3", 2, '2026-12-07T09:00:04.100Z', 'rcpt', ['code' => 250, 'status' => '2.1.5'], 'one@trace-proof.example.com'),
    $e("$conn.3", 3, '2026-12-07T09:00:04.200Z', 'spam_verdict', ['score' => '21.5', 'rules' => [['rule' => 'URIBL_BLOCKED', 'score' => '8.0'], ['rule' => 'BAYES_HIGH', 'score' => '4.0'], ['rule' => 'DKIM_INVALID', 'score' => '9.5']], 'outcome' => 'reject', 'thresholds' => $thresholds, 'header_fields' => 6, 'defects' => [], 'message_id' => 'bulk-7@example.org']),
    $e("$conn.3", 4, '2026-12-07T09:00:04.300Z', 'rejected', ['code' => 550, 'status' => '5.7.1', 'reason' => 'message refused as spam']),
];
$decoded = json_decode((string) json_encode($events, JSON_UNESCAPED_SLASHES), false);
$result = $services->mailTrace()->ingest(is_array($decoded) ? $decoded : []);
if ($result['skipped'] !== 0) {
    fwrite(STDERR, "{$result['skipped']} trace events were not valid.\n");
    exit(1);
}

file_put_contents($file, json_encode($seed + ['traces' => ['tagged' => "$conn.1", 'quarantined' => "$conn.2", 'refused' => "$conn.3"]], JSON_PRETTY_PRINT));
echo 'Seeded ' . $result['accepted'] . ' trace events of three messages into ' . $file . "\n";
