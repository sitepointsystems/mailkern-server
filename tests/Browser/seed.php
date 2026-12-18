<?php

declare(strict_types=1);

/*
 * Throw-away data for the real-browser proof of the row menus (tests/Browser/README.md). Run inside the
 * test image against its own MariaDB: it drops and recreates the `_test` database (tests/bootstrap.php),
 * then makes exactly N rows on each list page: N tenants, N users, N API keys and N members of the first
 * tenant, N sessions of the operator. Writes the operator's session token and the ids to /out/seed.json.
 *
 *   php tests/Browser/seed.php 20
 */

use Mailkern\Kernel\Services;
use Mailkern\Tenancy\Actor;

require dirname(__DIR__) . '/bootstrap.php';

$rows = max(1, (int) ($argv[1] ?? 1));
$out = $argv[2] ?? '/out/seed.json';
$services = Services::fromEnvironment();
$system = Actor::system();
$password = 'proof only, thrown away';

$operator = $services->userService()->create($system, ['email' => 'operator@example.com', 'name' => 'Olivia Operator', 'password' => $password, 'is_operator' => true]);
$tenant = $services->tenantService()->create($system, ['name' => 'Acme']);
$services->membershipService()->create($system, $tenant->publicId, ['email' => $operator->email, 'role' => 'owner']);
for ($i = 1; $i < $rows; $i++) {
    $services->tenantService()->create($system, ['name' => sprintf('Tenant %02d', $i)]);
    $user = $services->userService()->create($system, ['email' => sprintf('person%02d@example.com', $i), 'name' => sprintf('Person %02d', $i), 'password' => $password]);
    $services->membershipService()->create($system, $tenant->publicId, ['email' => $user->email, 'role' => $i % 3 === 0 ? 'member' : 'viewer']);
}
for ($i = 0; $i < $rows; $i++) {
    $services->apiKeyService()->create($system, $tenant->publicId, ['name' => sprintf('Server %02d', $i + 1)]);
}
$token = '';
for ($i = 0; $i < $rows; $i++) {
    $signedIn = $services->sessionAuth()->signIn($operator->email, $password, '10.0.0.' . ($i + 1), 'Proof browser ' . ($i + 1));
    $token = $token === '' ? $signedIn['token'] : $token;
}

file_put_contents($out, json_encode(['rows' => $rows, 'token' => $token, 'tenant' => $tenant->publicId, 'operator' => $operator->publicId], JSON_PRETTY_PRINT));
echo "Seeded $rows rows per list into {$out}\n";
