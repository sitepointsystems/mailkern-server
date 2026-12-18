<?php

declare(strict_types=1);

namespace Mailkern\Shared;

/**
 * E-mail address canonicalisation, so one address always gives one lookup hash: suppressions now, the
 * recipients of slice 7 later.
 *
 * Copied from HeySender (Shared/Email, commit 7250b5e): canonical() and domain(), namespace only. Left out:
 * mask() and the role-address list, which Mailkern does not use.
 */
final class Email
{
    /** Lowercase, trimmed, IDN domain to ASCII. Returns null when the address is not syntactically valid. */
    public static function canonical(string $raw): ?string
    {
        $email = trim($raw);
        if ($email === '' || strlen($email) > 320) {
            return null;
        }
        $at = strrpos($email, '@');
        if ($at === false || $at === 0 || $at === strlen($email) - 1) {
            return null;
        }
        $local = substr($email, 0, $at);
        $domain = substr($email, $at + 1);
        if (function_exists('idn_to_ascii')) {
            $ascii = idn_to_ascii($domain, IDNA_NONTRANSITIONAL_TO_ASCII, INTL_IDNA_VARIANT_UTS46);
            if (is_string($ascii) && $ascii !== '') {
                $domain = $ascii;
            }
        }
        $domain = strtolower($domain);
        $candidate = $local . '@' . $domain;
        if (filter_var($candidate, FILTER_VALIDATE_EMAIL) === false) {
            return null;
        }
        if (!str_contains($domain, '.')) {
            return null;
        }
        return strtolower($local) . '@' . $domain;
    }

    public static function domain(string $canonicalEmail): string
    {
        $at = strrpos($canonicalEmail, '@');
        return $at === false ? '' : substr($canonicalEmail, $at + 1);
    }
}
