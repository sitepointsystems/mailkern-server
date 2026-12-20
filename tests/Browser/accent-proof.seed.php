<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

/*
 * The accent proof's seed (work item #1444, tests/Browser/README.md), run by bin/proof after seed.php: the tenant
 * dashboard proof's data as it is, so the dashboard, the traces table and the dialog have something to show.
 *
 *   php tests/Browser/accent-proof.seed.php /out/seed.json
 */

require __DIR__ . '/dashboard-proof.seed.php';
