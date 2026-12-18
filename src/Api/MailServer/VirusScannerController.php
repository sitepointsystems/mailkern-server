<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\Api\MailServer;

use Mailkern\Api\ApiRequest;
use Mailkern\Api\ApiResult;
use Mailkern\MailServer\VirusScannerService;

/** virus_scanner.get (docs/VIRUS-SCANNING.md, slice V5): the platform's virus scanner as mk-mail sees it. */
final class VirusScannerController
{
    public function __construct(private readonly VirusScannerService $scanner)
    {
    }

    /** @return array<string, \Closure(ApiRequest): ApiResult> */
    public function handlers(): array
    {
        return [
            'virus_scanner.get' => function (ApiRequest $r): ApiResult {
                $tenant = $r->query['tenant'] ?? null;
                return new ApiResult(200, $this->scanner->get($r->actor, is_string($tenant) && $tenant !== '' ? $tenant : null));
            },
        ];
    }
}
