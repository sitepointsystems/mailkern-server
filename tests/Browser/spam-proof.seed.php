<?php

declare(strict_types=1);

/*
 * The spam screens proof's own seed (M5.5, tests/Browser/README.md), run by bin/proof after seed.php: the seed tenant
 * gets the mail domain spam-proof.example.com with the mailboxes one@ and two@, and one rule that blocks the domain
 * bulk.example for the whole tenant. Adds the mailboxes' ids to the seed file.
 *
 *   php tests/Browser/spam-proof.seed.php /out/seed.json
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
$directory->addDomain($tenant, 'spam-proof.example.com', Actor::system());
$ids = [];
foreach (['one', 'two'] as $local) {
    $directory->addMailbox($tenant, "$local@spam-proof.example.com", 'mailkern-proof-mailbox-password', Actor::system());
    $ids[$local] = (string) $services->db()->value('SELECT public_id FROM mailboxes WHERE address = ?', ["$local@spam-proof.example.com"]);
}
$services->senderRuleService()->create(Actor::system(), $tenant->publicId, ['sender' => 'bulk.example', 'action' => 'block']);

file_put_contents($file, json_encode($seed + ['mailboxes' => $ids], JSON_PRETTY_PRINT));
echo 'Seeded two mailboxes and one block rule into ' . $file . "\n";
