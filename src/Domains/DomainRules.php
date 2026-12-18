<?php

declare(strict_types=1);

namespace Mailkern\Domains;

use Mailkern\Kernel\Fields;
use Mailkern\Kernel\Ids;
use Mailkern\SesConnections\SesConnectionRepository;

/**
 * Validation of sending domain input:
 *
 * - domain (create only, fixed afterwards): a host name with at least two labels, lower-cased, without a
 *   trailing dot; at most 253 characters, labels of 1 to 63 letters, digits and hyphens. International
 *   names in their xn-- form. Not an e-mail address and not a URL.
 * - ses_connection_id: the public id of one of the tenant's SES connections (the service checks that).
 * - mail_from_domain: the custom MAIL FROM domain, a subdomain of the domain (bounce.example.com for
 *   example.com). Left out on create it is mail.<domain>; null means SES's own MAIL FROM (amazonses.com),
 *   which works but does not align SPF with the From domain for DMARC.
 */
final class DomainRules
{
    private const array CREATE = ['domain', 'ses_connection_id', 'mail_from_domain'];
    private const array UPDATE = ['ses_connection_id', 'mail_from_domain'];

    /**
     * @param array<string, mixed> $input
     * @return array{domain: string, ses_connection_id: string, mail_from_domain: ?string}
     */
    public static function forCreate(array $input): array
    {
        $f = (new Fields($input))->only(self::CREATE);
        $domain = self::host($f, $input, 'domain', 'Domain', true);
        self::connection($f, $input, true);
        if (!array_key_exists('mail_from_domain', $input)) {
            if ($domain !== null) {
                $f->accept('mail_from_domain', strlen('mail.' . $domain) <= 253 ? 'mail.' . $domain : null);
            }
        } else {
            self::mailFrom($f, $input, $domain);
        }
        /** @var array{domain: string, ses_connection_id: string, mail_from_domain: ?string} */
        return $f->done();
    }

    /**
     * @param array<string, mixed> $input
     * @return array{ses_connection_id?: string, mail_from_domain?: ?string}
     */
    public static function forUpdate(array $input, string $domain): array
    {
        $f = new Fields($input);
        if (array_key_exists('domain', $input)) {
            $f->error('domain', 'read_only', 'The domain name cannot be changed. Add the new domain and delete this one.');
            unset($input['domain']);
        }
        $f->only(array_merge(self::UPDATE, ['domain']));
        self::connection($f, $input, false);
        if (array_key_exists('mail_from_domain', $input)) {
            self::mailFrom($f, $input, $domain);
        }
        /** @var array{ses_connection_id?: string, mail_from_domain?: ?string} */
        return $f->done();
    }

    /** A host name as Mailkern stores it, or null when it is not one. */
    public static function normalize(string $value): ?string
    {
        $host = rtrim(strtolower(trim($value)), '.');
        if ($host === '' || strlen($host) > 253 || !str_contains($host, '.')) {
            return null;
        }
        $labels = explode('.', $host);
        foreach ($labels as $label) {
            if (preg_match('/^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/', $label) !== 1) {
                return null;
            }
        }
        $tld = end($labels);
        if (preg_match('/^([a-z]{2,63}|xn--[a-z0-9-]{1,59})$/', $tld) !== 1) {
            return null;
        }
        return $host;
    }

    /** @param array<string, mixed> $input */
    private static function host(Fields $f, array $input, string $name, string $label, bool $required): ?string
    {
        if (!array_key_exists($name, $input) || $input[$name] === null || $input[$name] === '') {
            if ($required) {
                $f->error($name, 'required', "$label is required.");
            }
            return null;
        }
        $value = $input[$name];
        if (!is_string($value)) {
            $f->error($name, 'type', "$label must be text.");
            return null;
        }
        if (str_contains($value, '@')) {
            $f->error($name, 'format', "Enter only the domain, without the part before the @: example.com rather than news@example.com.");
            return null;
        }
        if (str_contains($value, '://') || str_contains($value, '/')) {
            $f->error($name, 'format', "Enter only the domain, without https:// or a path: example.com.");
            return null;
        }
        if (preg_match('/[^\x20-\x7E]/', $value) === 1) {
            $f->error($name, 'format', "$label must be in its ASCII form. For an international name, enter the xn-- form your registrar shows.");
            return null;
        }
        $host = self::normalize($value);
        if ($host === null) {
            $f->error($name, 'format', "$label must be a domain name like example.com or news.example.com.");
            return null;
        }
        $f->accept($name, $host);
        return $host;
    }

    /** @param array<string, mixed> $input */
    private static function connection(Fields $f, array $input, bool $required): void
    {
        if (!array_key_exists('ses_connection_id', $input)) {
            if ($required) {
                $f->error('ses_connection_id', 'required', 'Choose the SES connection this domain sends through.');
            }
            return;
        }
        $value = $input['ses_connection_id'];
        if (!is_string($value) || !Ids::valid(trim($value), SesConnectionRepository::PREFIX)) {
            $f->error('ses_connection_id', 'format', 'Choose one of your SES connections.');
            return;
        }
        $f->accept('ses_connection_id', trim($value));
    }

    /** @param array<string, mixed> $input */
    private static function mailFrom(Fields $f, array $input, ?string $domain): void
    {
        if ($input['mail_from_domain'] === null || $input['mail_from_domain'] === '') {
            $f->accept('mail_from_domain', null);
            return;
        }
        $host = self::host($f, $input, 'mail_from_domain', 'MAIL FROM domain', false);
        if ($host === null || $domain === null) {
            return;
        }
        if (!str_ends_with($host, '.' . $domain)) {
            $f->error('mail_from_domain', 'not_subdomain', "The MAIL FROM domain must be a subdomain of $domain, like mail.$domain.");
        }
    }
}
