<?php

// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

declare(strict_types=1);

namespace Mailkern\MailServer;

use Mailkern\Domains\Dns\DnsResolver;

/**
 * DNS for the control-plane demo (#1490): a made-up zone that answers exactly the records it was given, and nothing
 * else. Nothing is looked up on the network. The demo seed fills it with the records Mailkern asks a mail domain to
 * publish, leaving some out on purpose, so a domain's page shows a real check with found and missing records.
 */
final class DemoZone implements DnsResolver
{
    /** @var array<string, list<string>> "TYPE name" => values */
    private array $records = [];

    /**
     * @param list<array<string, mixed>> $records records as MailDomainRecords and DkimKeys describe them (type, name, value)
     * @param list<string> $leaveOut the purposes not to publish
     */
    public function publish(array $records, array $leaveOut = []): self
    {
        foreach ($records as $record) {
            if (in_array($record['purpose'] ?? null, $leaveOut, true) || !isset($record['type'], $record['name'], $record['value'])) {
                continue;
            }
            $this->records[strtoupper((string) $record['type']) . ' ' . strtolower(rtrim((string) $record['name'], '.'))][] = (string) $record['value'];
        }
        return $this;
    }

    public function lookup(string $name, string $type): array
    {
        return $this->records[$type . ' ' . strtolower(rtrim($name, '.'))] ?? [];
    }
}
