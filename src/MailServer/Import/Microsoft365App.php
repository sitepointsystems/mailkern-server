<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer\Import;

use Mailkern\Kernel\Fields;

/**
 * An app registered in Microsoft Entra that imports from Microsoft 365 sign in with (#1095): its Application (client) ID
 * and the Directory (tenant) ID, or a domain of it. Neither is a secret: the app is a public client and has none.
 * $tenant null lets any organisation sign in, which Microsoft takes only from an app registered for more than one.
 *
 * The forms are those mk-mail checks (mailserver/internal/migrate/graph, clientIDForm and tenantForm), in lower case.
 */
final readonly class Microsoft365App
{
    private const string CLIENT_ID = '/\A[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\z/';
    private const string TENANT = '/\A[a-z0-9][a-z0-9.-]{0,252}\z/';

    public function __construct(public string $clientId, public ?string $tenant)
    {
        if (preg_match(self::CLIENT_ID, $clientId) !== 1) {
            throw new \InvalidArgumentException('A client ID is a GUID.');
        }
        if ($tenant !== null && preg_match(self::TENANT, $tenant) !== 1) {
            throw new \InvalidArgumentException('A tenant is a GUID or a domain.');
        }
    }

    /** The app of a row's two columns; null when the row has none. */
    public static function fromColumns(mixed $clientId, mixed $tenant): ?self
    {
        return $clientId === null ? null : new self((string) $clientId, $tenant === null ? null : (string) $tenant);
    }

    /**
     * The app a person typed, a request's microsoft_365. What is wrong goes into $fields, each under its field, and
     * null comes back.
     *
     * @param array<array-key, mixed> $input client_id and tenant (left out, null or empty for none)
     */
    public static function parse(array $input, Fields $fields): ?self
    {
        $ok = true;
        $bad = static function (string $name, string $code, string $message) use ($fields, &$ok): void {
            $fields->error("microsoft_365/$name", $code, $message);
            $ok = false;
        };
        foreach (array_keys($input) as $name) {
            if (!in_array($name, ['client_id', 'tenant'], true)) {
                $bad((string) $name, 'unknown_field', "There is no field \"$name\" here.");
            }
        }
        $clientId = $input['client_id'] ?? '';
        $clientId = is_string($clientId) ? strtolower(trim($clientId)) : null;
        if ($clientId === '') {
            $bad('client_id', 'required', 'The Application (client) ID is required: it is on the app\'s Overview page in Microsoft Entra.');
        } elseif ($clientId === null || preg_match(self::CLIENT_ID, $clientId) !== 1) {
            $bad('client_id', 'format', 'The Application (client) ID looks like 00000000-0000-0000-0000-000000000000: copy it from the app\'s Overview page in Microsoft Entra.');
        }
        $tenant = $input['tenant'] ?? '';
        $tenant = is_string($tenant) ? strtolower(trim($tenant)) : null;
        if ($tenant === null || ($tenant !== '' && preg_match(self::TENANT, $tenant) !== 1)) {
            $bad('tenant', 'format', 'The Directory (tenant) ID looks like 00000000-0000-0000-0000-000000000000, or is a domain of the organisation, such as example.com.');
        }
        return $ok ? new self((string) $clientId, $tenant === '' ? null : $tenant) : null;
    }

    public function equals(?self $other): bool
    {
        return $other !== null && $this->clientId === $other->clientId && $this->tenant === $other->tenant;
    }

    /** @return array{client_id: string, tenant: ?string} as the API, mk-mail's calls and the audit name it */
    public function toArray(): array
    {
        return ['client_id' => $this->clientId, 'tenant' => $this->tenant];
    }
}
