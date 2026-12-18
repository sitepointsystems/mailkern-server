<?php

declare(strict_types=1);

namespace Mailkern\MailServer\ClientSetup;

/**
 * Signs a set-up profile (work item #728): mk-mail signs it with the mail host's TLS certificate, which only it holds
 * (POST /internal/v1/profiles/sign; mailserver/internal/profilesign). The device then shows the profile as verified
 * when the certificate chains to a root it trusts.
 */
interface ProfileSigner
{
    /**
     * The profile signed (a CMS SignedData in DER, the profile inside), or null when it cannot be signed now: mk-mail
     * has no certificate yet, or cannot be reached. The caller then serves the profile unsigned.
     */
    public function sign(string $profile): ?string;
}
