<?php

declare(strict_types=1);

namespace Mailkern\MailServer\DomainConnect;

/**
 * Mailkern's Domain Connect template (work item #602): the file beside this class, mailkern.com.mail.json, is the
 * template submitted to the public Domain-Connect/Templates repository, and this class reads it and applies it the
 * way a DNS provider does (Domain Connect 2.3, sections "Template Record" and "Variables"), so the records the
 * provider will show the user can be listed before the user is sent there, and a test can prove the template writes
 * exactly the records the mail domain page asks for.
 *
 * - **Groups:** mx, spf, dkim, dmarc and srv. The service applies only the groups whose records are missing.
 * - **Host and name** are relative to the applied [host.]domain unless they end in a dot; "@" or empty is that name.
 * - **Variables** are "%name%", case-insensitive; host, domain and fqdn are built in. A value still holding a
 *   variable after replacement is refused, so a missing parameter can never reach a provider.
 * - **SPFM** (the SPF merge record) is rendered as the record a provider writes when the domain has no SPF record
 *   yet, `v=spf1 <rules> ~all`; with one, the provider merges the rules into it (the spec's "SPF Record Merging").
 */
final class DomainConnectTemplate
{
    public const string PROVIDER_ID = 'mailkern.com';
    public const string SERVICE_ID = 'mail';
    public const array GROUPS = ['mx', 'spf', 'dkim', 'dmarc', 'srv'];
    /** The variables each group needs, in the order the apply URL does not care about. */
    public const array GROUP_VARIABLES = [
        'mx' => ['mxhost'],
        'spf' => [],
        'dkim' => ['dkimrsa', 'dkimrsakey', 'dkimed', 'dkimedkey'],
        'dmarc' => [],
        'srv' => ['clienthost'],
    ];

    /** @param array<string, mixed> $template */
    private function __construct(public readonly array $template)
    {
    }

    public static function path(): string
    {
        return __DIR__ . '/' . self::PROVIDER_ID . '.' . self::SERVICE_ID . '.json';
    }

    public static function load(?string $path = null): self
    {
        $json = file_get_contents($path ?? self::path());
        $template = json_decode($json === false ? '' : $json, true, 32, JSON_THROW_ON_ERROR);
        if (!is_array($template)) {
            throw new \UnexpectedValueException('The Domain Connect template is not a JSON object.');
        }
        return new self($template);
    }

    /**
     * The template's problems, as the shared repository's rules state them; an empty list when it is sound.
     *
     * @return list<string>
     */
    public function problems(): array
    {
        $t = $this->template;
        $problems = [];
        foreach (['providerId', 'providerName', 'serviceId', 'serviceName', 'syncPubKeyDomain', 'records'] as $field) {
            if (!isset($t[$field]) || $t[$field] === '' || $t[$field] === []) {
                $problems[] = "$field is missing.";
            }
        }
        if (($t['providerId'] ?? null) !== self::PROVIDER_ID || ($t['serviceId'] ?? null) !== self::SERVICE_ID) {
            $problems[] = 'providerId and serviceId must be ' . self::PROVIDER_ID . ' and ' . self::SERVICE_ID . ', as the file name and the apply URL say.';
        }
        if (isset($t['warnPhishing'])) {
            $problems[] = 'warnPhishing must not be set beside syncPubKeyDomain.';
        }
        if (($t['syncBlock'] ?? false) !== false) {
            $problems[] = 'syncBlock must be false: Cloudflare supports only the synchronous flow.';
        }
        if (!is_int($t['version'] ?? null) || $t['version'] < 1) {
            $problems[] = 'version must be a whole number of at least 1.';
        }
        $used = [];
        foreach ((array) ($t['records'] ?? []) as $i => $record) {
            $at = 'Record ' . ((int) $i + 1);
            $type = (string) ($record['type'] ?? '');
            $group = (string) ($record['groupId'] ?? '');
            if (!in_array($group, self::GROUPS, true)) {
                $problems[] = "$at has groupId '$group', not one of " . implode(', ', self::GROUPS) . '.';
            }
            if (!in_array($type, ['MX', 'TXT', 'SRV', 'SPFM'], true)) {
                $problems[] = "$at has type '$type'; the template needs only MX, TXT, SRV and SPFM.";
            }
            if ($type === 'TXT' && preg_match('/^\s*v=spf1/i', (string) ($record['data'] ?? '')) === 1) {
                $problems[] = "$at is an SPF record as TXT: use SPFM, so an existing SPF record is merged, not doubled.";
            }
            if ($type !== 'SPFM' && (int) ($record['ttl'] ?? 0) < 1) {
                $problems[] = "$at needs a ttl of at least 1 (Cloudflare refuses 0).";
            }
            foreach (['host', 'name'] as $field) {
                if (stripos((string) ($record[$field] ?? ''), '%host%') !== false) {
                    $problems[] = "$at writes %host% into $field: the protocol appends the host itself.";
                }
            }
            foreach ($record as $value) {
                if (is_string($value) && preg_match_all('/%([a-z0-9]+)%/i', $value, $m) > 0) {
                    foreach ($m[1] as $name) {
                        $used[strtolower($name)][$group] = true;
                    }
                }
            }
        }
        foreach ($used as $name => $groups) {
            if (in_array($name, ['host', 'domain', 'fqdn'], true)) {
                continue;
            }
            foreach (array_keys($groups) as $group) {
                if (!in_array($name, self::GROUP_VARIABLES[$group] ?? [], true)) {
                    $problems[] = "Variable %$name% in group $group is not in GROUP_VARIABLES.";
                }
            }
        }
        foreach (self::GROUP_VARIABLES as $group => $names) {
            foreach ($names as $name) {
                if (!isset($used[$name][$group])) {
                    $problems[] = "GROUP_VARIABLES names %$name% for group $group, which the template does not use.";
                }
            }
        }
        return $problems;
    }

    /**
     * The records the template writes for the given groups, as a provider applies them: group, type, the absolute
     * name without its trailing dot, and the value in the notation the mail domain page uses.
     *
     * @param list<string> $groups
     * @param array<string, string> $variables
     * @return list<array{group: string, type: string, name: string, value: string}>
     */
    public function render(string $domain, string $host, array $groups, array $variables): array
    {
        $fqdn = $host === '' ? $domain : "$host.$domain";
        $values = ['host' => $host, 'domain' => $domain, 'fqdn' => $fqdn];
        foreach ($variables as $name => $value) {
            $values[strtolower($name)] = $value;
        }
        $out = [];
        foreach ((array) $this->template['records'] as $record) {
            $group = (string) $record['groupId'];
            if (!in_array($group, $groups, true)) {
                continue;
            }
            $sub = fn (string $field): string => self::substitute((string) ($record[$field] ?? ''), $values);
            $type = (string) $record['type'];
            [$type, $name, $value] = match ($type) {
                'MX' => ['MX', self::name($sub('host'), $fqdn), (int) $sub('priority') . ' ' . self::target($sub('pointsTo'), $fqdn) . '.'],
                'SPFM' => ['TXT', self::name($sub('host'), $fqdn), 'v=spf1 ' . $sub('spfRules') . ' ~all'],
                'TXT' => ['TXT', self::name($sub('host'), $fqdn), $sub('data') === '@' ? $fqdn : $sub('data')],
                'SRV' => ['SRV', $sub('service') . '.' . $sub('protocol') . '.' . self::name($sub('name'), $fqdn),
                    (int) $sub('priority') . ' ' . (int) $sub('weight') . ' ' . (int) $sub('port') . ' ' . self::target($sub('target'), $fqdn) . '.'],
                default => throw new \UnexpectedValueException("The template has a record of type $type, which Mailkern does not render."),
            };
            $out[] = ['group' => $group, 'type' => $type, 'name' => $name, 'value' => $value];
        }
        return $out;
    }

    /** @param array<string, string> $values */
    private static function substitute(string $text, array $values): string
    {
        $result = (string) preg_replace_callback('/%([a-z0-9]+)%/i', static function (array $m) use ($values): string {
            $name = strtolower($m[1]);
            if (!array_key_exists($name, $values)) {
                throw new \InvalidArgumentException("The template needs a value for %$name%.");
            }
            return $values[$name];
        }, $text);
        return $result;
    }

    private static function name(string $relative, string $fqdn): string
    {
        if ($relative === '' || $relative === '@') {
            return $fqdn;
        }
        return str_ends_with($relative, '.') ? rtrim($relative, '.') : "$relative.$fqdn";
    }

    private static function target(string $target, string $fqdn): string
    {
        return $target === '' || $target === '@' ? $fqdn : rtrim($target, '.');
    }
}
