<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

/*
 * The Import mail proof's own seed (M8.5 slice I4, work item #898, tests/Browser/README.md), run by bin/proof after
 * seed.php. The seed tenant (Acme) gets the mail domain import-proof.example and, for each width the proof runs at
 * (w1440, w375), five mailboxes with an import in a different state, made through the import service with fake
 * sources (no network, no real account):
 *   fresh-<w>   no import yet;
 *   code-<w>    a Microsoft 365 import waiting for its sign-in (the code FAKE-000n);
 *   running-<w> a Microsoft 365 import signed in and running: 5 of 12 folders, 1,234 messages, 5 MiB, 2 errors;
 *   full-<w>    an IMAP import paused because the mailbox is full;
 *   done-<w>    an IMAP import cancelled, then one finished with 3 errors (the report and Catch up).
 * The page's own server has no mail server, so a start from the browser is refused with 503 source_unavailable.
 *
 *   php tests/Browser/mailbox-import-proof.seed.php /out/seed.json
 */

use Mailkern\Kernel\Services;
use Mailkern\Tenancy\Actor;
use Mailkern\Tests\Fakes\FakeImapAccountCheck;
use Mailkern\Tests\Fakes\FakeMailImportSource;

// The autoloader only: tests/bootstrap.php would drop the database seed.php just filled.
require dirname(__DIR__, 2) . '/vendor/autoload.php';

$file = $argv[1] ?? '/out/seed.json';
$seed = json_decode((string) file_get_contents($file), true, flags: JSON_THROW_ON_ERROR);
$services = Services::fromEnvironment();
$system = Actor::system();
$tenant = (string) $seed['tenant'];

$source = new FakeMailImportSource($services->clock());
$check = new FakeImapAccountCheck();
$services->useMailImportSources(FakeMailImportSource::sources($source)->withImap($check));
$imports = $services->mailboxImportService();
$services->mailDomainService()->create($system, $tenant, ['domain' => 'import-proof.example']);
$mailbox = static fn (string $local): string => $services->mailboxService()->create($system, $tenant, ['address' => "$local@import-proof.example", 'password' => 'proof only, thrown away'])->publicId;
$progress = static function (string $id, array $report) use ($imports): void {
    $imports->reportProgress($id, $report + ['folders_total' => 0, 'folders_done' => 0, 'messages' => 0, 'bytes' => 0, 'errors' => 0]);
};
$imap = static function (string $user) use ($check): array {
    $check->accounts["imap.example.com:993/$user"] = 'proof only, thrown away';
    return ['source' => 'imap', 'imap' => ['host' => 'imap.example.com', 'username' => $user, 'password' => 'proof only, thrown away']];
};

$ids = [];
foreach (['w1440', 'w375'] as $w) {
    $ids[$w]['fresh'] = $mailbox("fresh-$w");

    $ids[$w]['code'] = $mailbox("code-$w");
    $imports->create($system, $tenant, $ids[$w]['code'], ['source' => 'microsoft_365']);

    $ids[$w]['running'] = $mailbox("running-$w");
    $running = $imports->create($system, $tenant, $ids[$w]['running'], ['source' => 'microsoft_365']);
    $source->approve((string) $running->signInUserCode, 'proof-refresh-token', "person-$w@example.com");
    $imports->checkSignIns();
    $progress($running->publicId, ['state' => 'running', 'folders_total' => 12, 'folders_done' => 5, 'messages' => 1234, 'bytes' => 5 * 1024 * 1024, 'errors' => 2, 'last_error' => 'the source could not give a message']);

    $ids[$w]['full'] = $mailbox("full-$w");
    $full = $imports->create($system, $tenant, $ids[$w]['full'], $imap("full-$w@example.com"));
    $progress($full->publicId, ['state' => 'running', 'folders_total' => 4, 'folders_done' => 2, 'messages' => 800, 'bytes' => 48 * 1024 * 1024]);
    $progress($full->publicId, ['state' => 'paused', 'reason' => 'quota_full', 'folders_total' => 4, 'folders_done' => 2, 'messages' => 812, 'bytes' => 49 * 1024 * 1024]);

    $ids[$w]['done'] = $mailbox("done-$w");
    $first = $imports->create($system, $tenant, $ids[$w]['done'], $imap("done-$w@example.com"));
    $progress($first->publicId, ['state' => 'running', 'folders_total' => 6, 'folders_done' => 1, 'messages' => 40, 'bytes' => 300000]);
    $imports->cancel($system, $tenant, $ids[$w]['done'], $first->publicId);
    usleep(5_000); // the second import's id sorts after the first's: ids carry their time
    $second = $imports->create($system, $tenant, $ids[$w]['done'], $imap("done-$w@example.com"));
    $progress($second->publicId, ['state' => 'finished', 'folders_total' => 6, 'folders_done' => 6, 'messages' => 2480, 'bytes' => 310 * 1024 * 1024, 'errors' => 3, 'last_error' => 'a message too large for the mailbox']);
    $ids[$w]['done_import'] = $second->publicId;
}

$seed['imports'] = $ids;
file_put_contents($file, json_encode($seed, JSON_PRETTY_PRINT));
echo 'Seeded the Import mail proof into ' . $file . "\n";
