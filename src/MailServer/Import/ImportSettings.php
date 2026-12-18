<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

use Mailkern\Kernel\Time;

/**
 * A tenant's import settings (#1095): the Microsoft 365 app its imports sign in with, null when it has none and they use
 * the mail server's own (MK_MAIL_M365_CLIENT_ID, which the control plane does not know). Version 0 is a tenant that
 * never set any.
 */
final readonly class ImportSettings
{
    public function __construct(
        public ?Microsoft365App $microsoft365,
        public int $version = 0,
        public ?string $updatedAt = null,
        public ?string $updatedBy = null,
    ) {
    }

    /** @param array<string, mixed>|null $row */
    public static function fromRow(?array $row): self
    {
        return $row === null ? new self(null) : new self(
            Microsoft365App::fromColumns($row['m365_client_id'], $row['m365_tenant']),
            (int) $row['version'],
            (string) $row['updated_at'],
            (string) $row['updated_by_label'],
        );
    }

    /** @return array<string, mixed> */
    public function toApi(string $tenantPublicId): array
    {
        return [
            'object' => 'import_settings',
            'tenant_id' => $tenantPublicId,
            'microsoft_365' => $this->microsoft365?->toArray(),
            'microsoft_365_from' => $this->microsoft365 === null ? 'installation' : 'tenant',
            'version' => $this->version,
            'updated_at' => Time::api($this->updatedAt),
            'updated_by' => $this->updatedBy,
        ];
    }
}
