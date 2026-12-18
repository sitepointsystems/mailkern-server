<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

/*
 * The visual pass proof's seed (work item #740, tests/Browser/README.md), run by bin/proof after seed.php: the
 * tenant dashboard proof's data as it is (a busy tenant, Acme, with an owner and a viewer; an empty one, Initech,
 * with its own owner), so the pages show full tables and empty states side by side.
 *
 *   php tests/Browser/visual-pass-proof.seed.php /out/seed.json
 */

require __DIR__ . '/dashboard-proof.seed.php';
