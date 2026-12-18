<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

/*
 * The shell proof's own seed (work item #719, tests/Browser/README.md), run by bin/proof after seed.php: on the
 * seed tenant (Acme) an owner, a member and a viewer with a session each; a child tenant "Customer One" under
 * Acme with an owner of its own; a second top-level tenant "Globex" the operator has not opened yet, where the
 * member works too (#742). Every person
 * is mailkern-proof-…@example.com and the password is thrown away with the run. Adds the sessions and ids to the
 * seed file.
 *
 *   php tests/Browser/shell-proof.seed.php /out/seed.json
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

$child = $services->tenantService()->createChild($system, $seed['tenant'], ['name' => 'Customer One']);
$globex = $services->tenantService()->create($system, ['name' => 'Globex']);

$sessions = [];
$people = [
    'owner' => ['Owen Owner', $seed['tenant'], 'owner'],
    'member' => ['Mia Member', $seed['tenant'], 'member'],
    'viewer' => ['Vera Viewer', $seed['tenant'], 'viewer'],
    'child_owner' => ['Chris Child', $child->publicId, 'owner'],
];
$ids = [];
foreach ($people as $key => [$name, $tenant, $role]) {
    $email = 'mailkern-proof-' . str_replace('_', '-', $key) . '@example.com';
    $user = $services->userService()->create($system, ['email' => $email, 'name' => $name, 'password' => $password]);
    $services->membershipService()->create($system, $tenant, ['email' => $email, 'role' => $role]);
    $sessions[$key] = $services->sessionAuth()->signIn($email, $password, '10.0.1.' . (count($sessions) + 1), 'Proof browser ' . $key)['token'];
    $ids[$key] = $user->publicId;
}
// The member works in two tenants (work item #742): the header's switcher lists both.
$services->membershipService()->create($system, $globex->publicId, ['email' => 'mailkern-proof-member@example.com', 'role' => 'member']);
file_put_contents($file, json_encode($seed + ['sessions' => $sessions, 'users' => $ids, 'child' => $child->publicId, 'globex' => $globex->publicId], JSON_PRETTY_PRINT));
echo 'Seeded the shell proof\'s people and tenants into ' . $file . "\n";
