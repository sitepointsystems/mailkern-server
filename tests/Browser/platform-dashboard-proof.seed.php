<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

/*
 * The platform dashboard proof's own seed (work item #739, tests/Browser/README.md), run by bin/proof after seed.php.
 * The seed tenant (Acme) gets 14 days of sending and a daily limit it has used 84 % of today; "Tenant 01" an SES
 * connection in a degraded state and an open notice; "Tenant 02" is suspended and "Tenant 03" deleted. Three
 * feedback events arrive, the newest three hours ago: one processed, one unmatched, one failed. The operator's
 * session is the shared seed's.
 *
 *   php tests/Browser/platform-dashboard-proof.seed.php /out/seed.json
 */

use Mailkern\Kernel\Services;
use Mailkern\Tenancy\Actor;

// The autoloader only: tests/bootstrap.php would drop the database seed.php just filled.
require dirname(__DIR__, 2) . '/vendor/autoload.php';

$file = $argv[1] ?? '/out/seed.json';
$seed = json_decode((string) file_get_contents($file), true, flags: JSON_THROW_ON_ERROR);
$services = Services::fromEnvironment();
$system = Actor::system();
$db = $services->db();
$tenants = $services->tenantService();

$acme = $services->tenantRepository()->find((string) $seed['tenant']) ?? throw new LogicException('no seed tenant');
$byName = [];
foreach ($db->rows('SELECT public_id, name FROM tenants') as $row) {
    $byName[(string) $row['name']] = (string) $row['public_id'];
}
$one = $services->tenantRepository()->find($byName['Tenant 01'] ?? throw new LogicException('seed with 3 rows')) ?? throw new LogicException('no Tenant 01');

// 14 days of sending across two tenants, today last (UTC).
$today = new DateTimeImmutable('today', new DateTimeZone('UTC'));
$pattern = [820, 940, 610, 120, 80, 1240, 1310, 1180, 1260, 330, 90, 1350, 1420, 420];
foreach ($pattern as $i => $accepted) {
    $day = $today->modify('-' . (13 - $i) . ' day')->format('Y-m-d');
    foreach ([$acme->id => $accepted, $one->id => intdiv($accepted, 3)] as $tenantId => $n) {
        $metrics = ['messages_accepted' => $n, 'messages_delivered' => max(0, $n - intdiv($n, 20)), 'messages_bounced' => intdiv($n, 40), 'messages_complained' => $i % 5 === 0 ? 1 : 0];
        foreach ($metrics as $metric => $count) {
            if ($count > 0) {
                $db->execute('INSERT INTO usage_daily (tenant_id, day, metric, count) VALUES (?, ?, ?, ?) ON DUPLICATE KEY UPDATE count = VALUES(count)', [$tenantId, $day, $metric, $count]);
            }
        }
    }
}
$tenants->update($system, $acme->publicId, $tenants->get($system, $acme->publicId)->version, ['limits' => ['daily_messages' => 500]]);
$tenants->update($system, $one->publicId, $tenants->get($system, $one->publicId)->version, ['limits' => ['daily_messages' => 5000]]);

// Tenant 01: an SES connection that is degraded, and an open notice.
$connection = $services->sesConnectionService()->create($system, $one->publicId, ['name' => 'Production, Ireland', 'region' => 'eu-west-1']);
$db->execute("UPDATE ses_connections SET state = 'degraded', state_reason = 'SES refused the last messages: the account is under review.' WHERE public_id = ?", [$connection->publicId]);
$endpoint = $services->webhookService()->create($system, $one->publicId, ['url' => 'http://127.0.0.1:9/mailkern-proof', 'description' => 'Orders', 'event_types' => ['*']])['endpoint'];
$services->noticeService()->endpointDisabled($endpoint, 'Disabled after 50 consecutive failed deliveries.');

// Tenant 02 suspended, Tenant 03 deleted.
$two = $byName['Tenant 02'] ?? throw new LogicException('no Tenant 02');
$tenants->update($system, $two, $tenants->get($system, $two)->version, ['status' => 'suspended']);
$tenants->delete($system, $byName['Tenant 03'] ?? throw new LogicException('no Tenant 03'));

// Three feedback events, the newest three hours ago.
$connectionId = (int) $db->value('SELECT id FROM ses_connections WHERE public_id = ?', [$connection->publicId]);
$raw = $services->rawEventRepository();
foreach ([['processed', 5], ['unmatched', 4], ['failed', 3]] as $n => [$state, $hoursAgo]) {
    $sns = "mailkern-proof-sns-$n";
    $id = $raw->add($one->id, $connectionId, $raw::checksum($connection->publicId, $sns), $sns, 'Notification', 'arn:aws:sns:eu-west-1:000000000000:mailkern-proof', 'Delivery', "mailkern-proof-ses-$n", '{"Type":"Notification"}');
    $raw->finish($id, $state, $state === 'failed' ? 'The record could not be read.' : null);
    $db->execute('UPDATE provider_raw_events SET received_at = UTC_TIMESTAMP(3) - INTERVAL ? HOUR WHERE id = ?', [$hoursAgo, $id]);
}

echo 'Seeded the platform dashboard proof into ' . $file . "\n";
