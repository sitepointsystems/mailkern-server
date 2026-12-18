<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

/*
 * The profile picture proof's own seed (work item #737, tests/Browser/README.md), run by bin/proof after seed.php:
 * an owner of the seed tenant (Acme) with a session, and two files for the browser to choose: a PNG photo-like
 * picture (a 900 by 600 landscape with a centred face-like disc, so the square crop shows) and a GIF, which the
 * page must refuse. The person is mailkern-proof-…@example.com and the password is thrown away with the run.
 *
 *   php tests/Browser/profile-picture-proof.seed.php /out/seed.json
 */

use Mailkern\Kernel\Services;
use Mailkern\Tenancy\Actor;

require dirname(__DIR__, 2) . '/vendor/autoload.php';

$file = $argv[1] ?? '/out/seed.json';
$out = dirname($file);
$seed = json_decode((string) file_get_contents($file), true, flags: JSON_THROW_ON_ERROR);
$services = Services::fromEnvironment();
$system = Actor::system();
$password = 'proof only, thrown away';

$email = 'mailkern-proof-owner@example.com';
$user = $services->userService()->create($system, ['email' => $email, 'name' => 'Owen Owner', 'password' => $password]);
$services->membershipService()->create($system, $seed['tenant'], ['email' => $email, 'role' => 'owner']);
$session = $services->sessionAuth()->signIn($email, $password, '10.0.1.1', 'Proof browser owner')['token'];

$image = imagecreatetruecolor(900, 600);
for ($y = 0; $y < 600; $y++) {
    imageline($image, 0, $y, 899, $y, (int) imagecolorallocate($image, 30 + intdiv($y, 6), 90 + intdiv($y, 8), 160));
}
imagefilledellipse($image, 450, 300, 360, 360, (int) imagecolorallocate($image, 245, 200, 150));
imagefilledellipse($image, 390, 260, 40, 40, (int) imagecolorallocate($image, 40, 40, 40));
imagefilledellipse($image, 510, 260, 40, 40, (int) imagecolorallocate($image, 40, 40, 40));
imagearc($image, 450, 330, 180, 120, 20, 160, (int) imagecolorallocate($image, 120, 40, 40));
imagepng($image, "$out/picture.png");
imagegif(imagecreatetruecolor(40, 40), "$out/picture.gif");

file_put_contents($file, json_encode($seed + ['sessions' => ['owner' => $session], 'users' => ['owner' => $user->publicId]], JSON_PRETTY_PRINT));
echo 'Seeded the profile picture proof into ' . $file . "\n";
