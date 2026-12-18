<?php

declare(strict_types=1);

namespace Mailkern\Domains;

/**
 * The state of a sending domain, derived from what the last check found (docs/PLAN.md section 9, slice 5):
 *
 *   pending   → the SES identity does not exist yet (no working key on the connection, or SES refused it)
 *   verifying → the identity exists; SES or DNS does not see every DKIM record yet
 *   verified  → SES reports DKIM SUCCESS and DNS shows every DKIM CNAME
 *   failing   → it was verified (or SES says DKIM failed) and now SES or DNS does not agree any more
 *
 * Verified needs SES and DNS to agree: SES alone can lag behind a removed record for days, DNS alone does
 * not prove SES signs. MAIL FROM and DMARC are advised and never hold a domain back. Each state carries
 * one sentence saying what to do next.
 */
final class DomainState
{
    public const string PENDING = 'pending';
    public const string VERIFYING = 'verifying';
    public const string VERIFIED = 'verified';
    public const string FAILING = 'failing';

    public const array ALL = [self::PENDING, self::VERIFYING, self::VERIFIED, self::FAILING];

    public const array LABELS = [
        self::PENDING => 'Pending',
        self::VERIFYING => 'Verifying',
        self::VERIFIED => 'Verified',
        self::FAILING => 'Failing',
    ];

    /**
     * @param bool $connectionUsable the connection has a key AWS accepted
     * @param string|null $identityError why SES refused to create or read the identity, or null
     * @param string|null $dkimStatus SES's DKIM status: success, failed, temporary_failure, not_started, pending
     * @param int $dkimRecords DKIM records expected
     * @param int $dkimFound of those, found in DNS
     * @param bool $wasVerified the domain was verified at some point (verified_at is set)
     * @return array{state: string, reason: string}
     */
    public static function derive(
        bool $connectionUsable,
        bool $identityCreated,
        ?string $identityError,
        ?string $dkimStatus,
        int $dkimRecords,
        int $dkimFound,
        bool $wasVerified,
    ): array {
        if (!$identityCreated) {
            if ($identityError !== null) {
                return self::is(self::PENDING, $identityError);
            }
            if (!$connectionUsable) {
                return self::is(self::PENDING, 'The SES connection has no working key yet. Fix the connection, then check this domain again.');
            }
            return self::is(self::PENDING, 'Mailkern creates the domain in SES at the next check. Use "Check now".');
        }
        $dnsComplete = $dkimRecords > 0 && $dkimFound === $dkimRecords;
        $missing = $dkimRecords - $dkimFound;
        if ($dkimStatus === 'success' && $dnsComplete) {
            return self::is(self::VERIFIED, 'Verified: SES signs with DKIM and the records are published.');
        }
        if ($dkimStatus === 'failed') {
            return self::is(self::FAILING, 'SES could not find the DKIM records for 72 hours and stopped looking. Publish the DKIM records below; then delete the identity in the SES console, and Mailkern creates it again at the next check.');
        }
        if ($wasVerified) {
            return self::is(self::FAILING, $dnsComplete
                ? 'SES no longer reports DKIM as verified. Check that the DKIM records below are still published.'
                : self::plural($missing, 'DKIM record is', 'DKIM records are') . ' no longer found in DNS. Publish them again as shown below.');
        }
        if ($dkimRecords === 0) {
            return self::is(self::VERIFYING, 'SES has not handed out the DKIM keys yet. Check again in a minute.');
        }
        if (!$dnsComplete) {
            return self::is(self::VERIFYING, 'Publish the DNS records below at your DNS host. ' . self::plural($missing, 'DKIM record is', 'DKIM records are') . ' not found yet.');
        }
        return self::is(self::VERIFYING, 'The DKIM records are published. SES confirms them within a few minutes to an hour; Mailkern checks again by itself.');
    }

    private static function plural(int $n, string $one, string $many): string
    {
        return $n === 1 ? "1 $one" : "$n $many";
    }

    /** @return array{state: string, reason: string} */
    private static function is(string $state, string $reason): array
    {
        return ['state' => $state, 'reason' => mb_substr($reason, 0, 500)];
    }
}
